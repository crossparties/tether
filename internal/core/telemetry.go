package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// TelemetrySchemaVersion tracks .tether/telemetry.db schema version for fast-path startup.
const TelemetrySchemaVersion = 1

const (
	TelemetryModeFull    = "full"
	TelemetryModeMinimal = "minimal"
	TelemetryModeOff     = "off"

	DefaultTelemetryRetentionDays    = 14
	DefaultTelemetryMaxRowsPerThread = 10000
)

var requiredTelemetryTables = []string{
	"token_usage_ledger",
	"step_tool_traces",
	"thread_inspected_files",
	"turn_runtime_state",
	"turn_snapshots",
}

// TokenUsageRecord captures one completed LLM API call persisted to .tether/telemetry.db.
type TokenUsageRecord struct {
	ID               int64  `json:"id,omitempty"`
	ThreadID         string `json:"thread_id"`
	CrewID           string `json:"crew_id,omitempty"`
	TurnID           string `json:"turn_id"`
	Step             int    `json:"step"`
	UsageID          string `json:"usage_id"`
	KeyID            string `json:"key_id,omitempty"`
	Provider         string `json:"provider,omitempty"`
	Model            string `json:"model,omitempty"`
	PromptTokens     int    `json:"prompt_tokens"`
	CachedTokens     int    `json:"cached_tokens"`
	MissTokens       int    `json:"miss_tokens"`
	CompletionTokens int    `json:"completion_tokens"`
	TTFTMs           int64  `json:"ttft_ms"`
	ContextWindow    int    `json:"context_window"`
	AnatomyJSON      string `json:"anatomy_json,omitempty"`
	CreatedAt        string `json:"created_at,omitempty"`
}

// ContextAnatomy breaks down active prompt tokens into human-legible buckets.
type ContextAnatomy struct {
	System     int `json:"sys"`
	RepoMap    int `json:"repomap"`
	Tools      int `json:"tools"`
	Chat       int `json:"chat"`
	ToolOutput int `json:"tool_out"`
	Condense   int `json:"condense"`
}

// UsageAggregate summarizes persisted token usage grouped by usage_id.
type UsageAggregate struct {
	UsageID          string  `json:"usage_id"`
	Calls            int     `json:"calls"`
	PromptTokens     int     `json:"prompt_tokens"`
	CachedTokens     int     `json:"cached_tokens"`
	MissTokens       int     `json:"miss_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	LastTurnTokens   int     `json:"last_turn_tokens"`
	LastCacheHit     int     `json:"last_cache_hit"`
	LastCacheMiss    int     `json:"last_cache_miss"`
	LastTTFTMs       int64   `json:"last_ttft_ms"`
	ContextWindow    int     `json:"context_window"`
	CacheHitRatio    float64 `json:"cache_hit_ratio"`
	ContextPressure  float64 `json:"context_pressure"`
}

// StepToolTrace records one tool invocation's cost, dedup status, and target path.
type StepToolTrace struct {
	ID              int64  `json:"id,omitempty"`
	ThreadID        string `json:"thread_id"`
	CrewID          string `json:"crew_id,omitempty"`
	TurnID          string `json:"turn_id"`
	Step            int    `json:"step"`
	EventSeq        int    `json:"event_seq"`
	ToolName        string `json:"tool_name"`
	RelPath         string `json:"rel_path,omitempty"`
	StartLine       int    `json:"start_line,omitempty"`
	EndLine         int    `json:"end_line,omitempty"`
	ArgsHash        string `json:"args_hash,omitempty"`
	OutputBytes     int    `json:"output_bytes"`
	OutputTokensEst int    `json:"output_tokens_est"`
	SavedTokensEst  int    `json:"saved_tokens_est"`
	WasDedupSkip    bool   `json:"was_dedup_skip"`
	IsError         bool   `json:"is_error"`
	IsReadOnly      bool   `json:"is_readonly"`
	DurationMs      int64  `json:"duration_ms"`
	CreatedAt       string `json:"created_at,omitempty"`
}

// ToolCostStat aggregates call volume, output tokens, and dedup savings per tool.
type ToolCostStat struct {
	ToolName        string `json:"tool_name"`
	Calls           int    `json:"calls"`
	DedupSkips      int    `json:"dedup_skips"`
	ErrorCount      int    `json:"error_count"`
	OutputBytes     int64  `json:"output_bytes"`
	OutputTokensEst int64  `json:"output_tokens_est"`
	SavedTokensEst  int64  `json:"saved_tokens_est"`
}

// HotFileStat aggregates repeated inspections on a single workspace file.
type HotFileStat struct {
	RelPath         string `json:"rel_path"`
	InspectCalls    int    `json:"inspect_calls"`
	DedupSkips      int    `json:"dedup_skips"`
	OutputTokensEst int64  `json:"output_tokens_est"`
	SavedTokensEst  int64  `json:"saved_tokens_est"`
}

// InspectedFileRecord tracks a file/range inspected in a thread along with its content SHA-256
// and condensation epoch so dedup stays accurate across condensation and restarts.
type InspectedFileRecord struct {
	ThreadID          string `json:"thread_id"`
	RelPath           string `json:"rel_path"`
	StartLine         int    `json:"start_line"`
	EndLine           int    `json:"end_line"`
	ContentSHA256     string `json:"content_sha256"`
	LastTurnID        string `json:"last_turn_id,omitempty"`
	LastStep          int    `json:"last_step"`
	LastCondenseEpoch int    `json:"last_condense_epoch"`
	InspectCount      int    `json:"inspect_count"`
	SummaryNote       string `json:"summary_note,omitempty"`
	Invalidated       bool   `json:"invalidated"`
	UpdatedAt         string `json:"updated_at,omitempty"`
}

// TurnRuntimeState persists operational Runner state that previously lived only in RAM.
type TurnRuntimeState struct {
	ThreadID         string   `json:"thread_id"`
	CrewID           string   `json:"crew_id,omitempty"`
	CondenseEpoch    int      `json:"condense_epoch"`
	LastPromptMode   string   `json:"last_prompt_mode,omitempty"`
	LastTodoDigest   string   `json:"last_todo_digest,omitempty"`
	PendingNotices   []string `json:"pending_notices,omitempty"`
	StuckStreakSig   string   `json:"stuck_streak_sig,omitempty"`
	StuckStreakCount int      `json:"stuck_streak_count"`
	ReadOnlySteps    int      `json:"readonly_steps"`
	WarmCacheLastAt  string   `json:"warm_cache_last_at,omitempty"`
	WarmCachePings   int      `json:"warm_cache_pings"`
	UpdatedAt        string   `json:"updated_at,omitempty"`
}

// TurnSnapshotRecord indexes one file mutation captured by .tether/snapshots/.
type TurnSnapshotRecord struct {
	TurnID       string `json:"turn_id"`
	ThreadID     string `json:"thread_id,omitempty"`
	CrewID       string `json:"crew_id,omitempty"`
	RelPath      string `json:"rel_path"`
	State        string `json:"state"`
	PreHash      string `json:"pre_hash,omitempty"`
	PostHash     string `json:"post_hash,omitempty"`
	LinesAdded   int    `json:"lines_added"`
	LinesRemoved int    `json:"lines_removed"`
	CreatedAt    string `json:"created_at,omitempty"`
}

// TelemetryDBStats reports storage footprint and row counts across Tether's 3 SQLite DBs.
type TelemetryDBStats struct {
	TelemetryMode       string `json:"telemetry_mode"`
	SessionDBBytes      int64  `json:"session_db_bytes"`
	SessionWALBytes     int64  `json:"session_wal_bytes"`
	TelemetryDBBytes    int64  `json:"telemetry_db_bytes"`
	TelemetryWALBytes   int64  `json:"telemetry_wal_bytes"`
	CacheDBBytes        int64  `json:"cache_db_bytes"`
	CacheWALBytes       int64  `json:"cache_wal_bytes"`
	UsageLedgerRows     int    `json:"usage_ledger_rows"`
	StepTraceRows       int    `json:"step_trace_rows"`
	InspectedFileRows   int    `json:"inspected_file_rows"`
	ConversationEvents  int    `json:"conversation_events"`
	VisibleEvents       int    `json:"visible_events"`
	DecisionsCount      int    `json:"decisions_count"`
	PatternsCount       int    `json:"patterns_count"`
	SessionContextRows  int    `json:"session_context_rows"`
	TotalSavedTokensEst int64  `json:"total_saved_tokens_est"`
}

// TelemetryMode returns the workspace's configured telemetry mode: "full" (default), "minimal", or "off".
func (e *Engine) TelemetryMode() string {
	if e == nil || e.readDB == nil {
		return TelemetryModeFull
	}
	v, err := e.GetProjectSetting("telemetry_mode")
	if err != nil {
		return TelemetryModeFull
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case TelemetryModeOff:
		return TelemetryModeOff
	case TelemetryModeMinimal:
		return TelemetryModeMinimal
	default:
		return TelemetryModeFull
	}
}

// TelemetryWriteDB lazily initializes and returns the serialized write pool for .tether/telemetry.db.
func (e *Engine) TelemetryWriteDB() (*sql.DB, error) {
	if err := e.ensureTelemetryDB(); err != nil {
		return nil, err
	}
	e.telemetryMu.Lock()
	defer e.telemetryMu.Unlock()
	return e.telemetryWriteDB, nil
}

// TelemetryReadDB lazily initializes and returns the concurrent read-only pool for .tether/telemetry.db.
func (e *Engine) TelemetryReadDB() (*sql.DB, error) {
	if err := e.ensureTelemetryDB(); err != nil {
		return nil, err
	}
	e.telemetryMu.Lock()
	defer e.telemetryMu.Unlock()
	return e.telemetryReadDB, nil
}

func (e *Engine) ensureTelemetryDB() error {
	if e == nil {
		return fmt.Errorf("engine is nil")
	}
	e.telemetryMu.Lock()
	defer e.telemetryMu.Unlock()
	if e.telemetryClosed {
		return fmt.Errorf("engine is closed")
	}
	if e.telemetryWriteDB != nil && e.telemetryReadDB != nil {
		return nil
	}
	tetherDir := filepath.Join(e.Workspace, ".tether")
	if err := os.MkdirAll(tetherDir, 0755); err != nil {
		return fmt.Errorf("create .tether directory: %w", err)
	}
	telePath := filepath.Join(tetherDir, "telemetry.db")
	wdb, err := sql.Open("sqlite", sqliteDSN(telePath, false))
	if err != nil {
		return fmt.Errorf("open .tether/telemetry.db write pool: %w", err)
	}
	wdb.SetMaxOpenConns(1)
	wdb.SetMaxIdleConns(1)

	if err := migrateTelemetryDB(wdb); err != nil {
		_ = wdb.Close()
		return fmt.Errorf("migrate telemetry.db: %w", err)
	}

	rdb, err := sql.Open("sqlite", sqliteDSN(telePath, true))
	if err != nil {
		_ = wdb.Close()
		return fmt.Errorf("open .tether/telemetry.db read pool: %w", err)
	}
	rdb.SetMaxOpenConns(4)
	rdb.SetMaxIdleConns(2)
	if err := rdb.Ping(); err != nil {
		_ = rdb.Close()
		_ = wdb.Close()
		return fmt.Errorf("ping .tether/telemetry.db read pool: %w", err)
	}

	e.telemetryWriteDB = wdb
	e.telemetryReadDB = rdb
	return nil
}

func (e *Engine) closeTelemetryDB() error {
	e.telemetryMu.Lock()
	defer e.telemetryMu.Unlock()
	e.telemetryClosed = true
	var errs []error
	if e.telemetryReadDB != nil {
		if err := e.telemetryReadDB.Close(); err != nil {
			errs = append(errs, err)
		}
		e.telemetryReadDB = nil
	}
	if e.telemetryWriteDB != nil {
		_, _ = e.telemetryWriteDB.Exec("PRAGMA optimize; PRAGMA wal_checkpoint(TRUNCATE);")
		if err := e.telemetryWriteDB.Close(); err != nil {
			errs = append(errs, err)
		}
		e.telemetryWriteDB = nil
	}
	return errors.Join(errs...)
}

func migrateTelemetryDB(wdb *sql.DB) error {
	var currentVersion int
	_ = wdb.QueryRow("PRAGMA user_version;").Scan(&currentVersion)
	if currentVersion >= TelemetrySchemaVersion {
		missing, err := missingTablesOn(wdb.QueryRow, requiredTelemetryTables)
		if err == nil && len(missing) == 0 {
			return nil
		}
	}

	ctx := context.Background()
	conn, err := wdb.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE;"); err != nil {
		return fmt.Errorf("begin telemetry migration: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, "ROLLBACK;")
		}
	}()

	currentVersion = 0
	_ = conn.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&currentVersion)
	if currentVersion >= TelemetrySchemaVersion {
		missing, merr := missingTablesOn(func(q string, args ...any) *sql.Row {
			return conn.QueryRowContext(ctx, q, args...)
		}, requiredTelemetryTables)
		if merr == nil && len(missing) == 0 {
			if _, err := conn.ExecContext(ctx, "COMMIT;"); err != nil {
				return err
			}
			committed = true
			return nil
		}
	}

	schema := `
	CREATE TABLE IF NOT EXISTS token_usage_ledger (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		thread_id TEXT NOT NULL,
		crew_id TEXT NOT NULL DEFAULT '',
		turn_id TEXT NOT NULL DEFAULT '',
		step INTEGER NOT NULL DEFAULT 0,
		usage_id TEXT NOT NULL DEFAULT 'main',
		key_id TEXT NOT NULL DEFAULT '',
		provider TEXT NOT NULL DEFAULT '',
		model TEXT NOT NULL DEFAULT '',
		prompt_tokens INTEGER NOT NULL DEFAULT 0,
		cached_tokens INTEGER NOT NULL DEFAULT 0,
		miss_tokens INTEGER NOT NULL DEFAULT 0,
		completion_tokens INTEGER NOT NULL DEFAULT 0,
		ttft_ms INTEGER NOT NULL DEFAULT 0,
		context_window INTEGER NOT NULL DEFAULT 128000,
		anatomy_json TEXT NOT NULL DEFAULT '{}',
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);
	CREATE INDEX IF NOT EXISTS idx_usage_ledger_thread ON token_usage_ledger(thread_id, id DESC);
	CREATE INDEX IF NOT EXISTS idx_usage_ledger_turn ON token_usage_ledger(thread_id, turn_id, step);
	CREATE INDEX IF NOT EXISTS idx_usage_ledger_key ON token_usage_ledger(key_id, created_at DESC);

	CREATE TABLE IF NOT EXISTS step_tool_traces (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		thread_id TEXT NOT NULL,
		crew_id TEXT NOT NULL DEFAULT '',
		turn_id TEXT NOT NULL DEFAULT '',
		step INTEGER NOT NULL DEFAULT 0,
		event_seq INTEGER NOT NULL DEFAULT 0,
		tool_name TEXT NOT NULL,
		rel_path TEXT NOT NULL DEFAULT '',
		start_line INTEGER NOT NULL DEFAULT 0,
		end_line INTEGER NOT NULL DEFAULT 0,
		args_hash TEXT NOT NULL DEFAULT '',
		output_bytes INTEGER NOT NULL DEFAULT 0,
		output_tokens_est INTEGER NOT NULL DEFAULT 0,
		saved_tokens_est INTEGER NOT NULL DEFAULT 0,
		was_dedup_skip INTEGER NOT NULL DEFAULT 0,
		is_error INTEGER NOT NULL DEFAULT 0,
		is_readonly INTEGER NOT NULL DEFAULT 0,
		duration_ms INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);
	CREATE INDEX IF NOT EXISTS idx_step_traces_turn ON step_tool_traces(thread_id, turn_id, step);
	CREATE INDEX IF NOT EXISTS idx_step_traces_tool ON step_tool_traces(thread_id, tool_name, rel_path);

	CREATE TABLE IF NOT EXISTS thread_inspected_files (
		thread_id TEXT NOT NULL,
		rel_path TEXT NOT NULL,
		start_line INTEGER NOT NULL DEFAULT 0,
		end_line INTEGER NOT NULL DEFAULT 0,
		content_sha256 TEXT NOT NULL DEFAULT '',
		last_turn_id TEXT NOT NULL DEFAULT '',
		last_step INTEGER NOT NULL DEFAULT 0,
		last_condense_epoch INTEGER NOT NULL DEFAULT 0,
		inspect_count INTEGER NOT NULL DEFAULT 1,
		summary_note TEXT NOT NULL DEFAULT '',
		invalidated INTEGER NOT NULL DEFAULT 0,
		updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (thread_id, rel_path, start_line, end_line)
	);
	CREATE INDEX IF NOT EXISTS idx_inspected_active ON thread_inspected_files(thread_id, invalidated, rel_path);

	CREATE TABLE IF NOT EXISTS turn_runtime_state (
		thread_id TEXT NOT NULL,
		crew_id TEXT NOT NULL DEFAULT '',
		condense_epoch INTEGER NOT NULL DEFAULT 0,
		last_prompt_mode TEXT NOT NULL DEFAULT '',
		last_todo_digest TEXT NOT NULL DEFAULT '',
		pending_notices_json TEXT NOT NULL DEFAULT '[]',
		stuck_streak_sig TEXT NOT NULL DEFAULT '',
		stuck_streak_count INTEGER NOT NULL DEFAULT 0,
		readonly_steps INTEGER NOT NULL DEFAULT 0,
		warm_cache_last_at TEXT NOT NULL DEFAULT '',
		warm_cache_pings INTEGER NOT NULL DEFAULT 0,
		updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (thread_id, crew_id)
	);

	CREATE TABLE IF NOT EXISTS turn_snapshots (
		turn_id TEXT NOT NULL,
		thread_id TEXT NOT NULL DEFAULT '',
		crew_id TEXT NOT NULL DEFAULT '',
		rel_path TEXT NOT NULL,
		state TEXT NOT NULL DEFAULT 'modified',
		pre_hash TEXT NOT NULL DEFAULT '',
		post_hash TEXT NOT NULL DEFAULT '',
		lines_added INTEGER NOT NULL DEFAULT 0,
		lines_removed INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (turn_id, rel_path)
	);
	CREATE INDEX IF NOT EXISTS idx_turn_snapshots_thread ON turn_snapshots(thread_id, created_at DESC);
	`
	if _, err := conn.ExecContext(ctx, schema); err != nil {
		return err
	}
	if currentVersion < TelemetrySchemaVersion {
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d;", TelemetrySchemaVersion)); err != nil {
			return err
		}
	}
	if _, err := conn.ExecContext(ctx, "COMMIT;"); err != nil {
		return err
	}
	committed = true
	return nil
}

// RecordTokenUsage persists one API call's token and KV-cache metrics into .tether/telemetry.db.
func (e *Engine) RecordTokenUsage(rec TokenUsageRecord) error {
	if e == nil || e.TelemetryMode() == TelemetryModeOff {
		return nil
	}
	wdb, err := e.TelemetryWriteDB()
	if err != nil {
		return err
	}
	if strings.TrimSpace(rec.ThreadID) == "" {
		rec.ThreadID = e.SessionID
	}
	if strings.TrimSpace(rec.UsageID) == "" {
		rec.UsageID = "main"
	}
	if rec.ContextWindow <= 0 {
		rec.ContextWindow = 128000
	}
	if strings.TrimSpace(rec.AnatomyJSON) == "" {
		rec.AnatomyJSON = "{}"
	}
	_, err = wdb.Exec(`
		INSERT INTO token_usage_ledger (
			thread_id, crew_id, turn_id, step, usage_id, key_id, provider, model,
			prompt_tokens, cached_tokens, miss_tokens, completion_tokens, ttft_ms,
			context_window, anatomy_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, rec.ThreadID, rec.CrewID, rec.TurnID, rec.Step, rec.UsageID, rec.KeyID, rec.Provider, rec.Model,
		rec.PromptTokens, rec.CachedTokens, rec.MissTokens, rec.CompletionTokens, rec.TTFTMs,
		rec.ContextWindow, rec.AnatomyJSON)
	return err
}

// ListTokenWaterfall returns recent LLM call usage rows for threadID (or all threads if empty) ordered oldest-to-newest.
func (e *Engine) ListTokenWaterfall(threadID string, limit int) ([]TokenUsageRecord, error) {
	if e == nil {
		return nil, nil
	}
	rdb, err := e.TelemetryReadDB()
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 40
	}
	if limit > 200 {
		limit = 200
	}
	tid := strings.TrimSpace(threadID)
	var rows *sql.Rows
	if tid != "" {
		rows, err = rdb.Query(`
			SELECT id, thread_id, crew_id, turn_id, step, usage_id, key_id, provider, model,
			       prompt_tokens, cached_tokens, miss_tokens, completion_tokens, ttft_ms,
			       context_window, anatomy_json, COALESCE(created_at, '')
			FROM token_usage_ledger
			WHERE thread_id = ?
			ORDER BY id DESC
			LIMIT ?
		`, tid, limit)
	} else {
		rows, err = rdb.Query(`
			SELECT id, thread_id, crew_id, turn_id, step, usage_id, key_id, provider, model,
			       prompt_tokens, cached_tokens, miss_tokens, completion_tokens, ttft_ms,
			       context_window, anatomy_json, COALESCE(created_at, '')
			FROM token_usage_ledger
			ORDER BY id DESC
			LIMIT ?
		`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TokenUsageRecord
	for rows.Next() {
		var r TokenUsageRecord
		if err := rows.Scan(
			&r.ID, &r.ThreadID, &r.CrewID, &r.TurnID, &r.Step, &r.UsageID, &r.KeyID, &r.Provider, &r.Model,
			&r.PromptTokens, &r.CachedTokens, &r.MissTokens, &r.CompletionTokens, &r.TTFTMs,
			&r.ContextWindow, &r.AnatomyJSON, &r.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// AggregateTokenUsage aggregates cumulative and latest call metrics grouped by usage_id.
func (e *Engine) AggregateTokenUsage(threadID string) ([]UsageAggregate, error) {
	if e == nil {
		return nil, nil
	}
	rdb, err := e.TelemetryReadDB()
	if err != nil {
		return nil, err
	}
	tid := strings.TrimSpace(threadID)
	where := ""
	var args []any
	if tid != "" {
		where = "WHERE thread_id = ?"
		args = append(args, tid)
	}
	rows, err := rdb.Query(`
		SELECT usage_id, COUNT(*), COALESCE(SUM(prompt_tokens),0), COALESCE(SUM(cached_tokens),0),
		       COALESCE(SUM(miss_tokens),0), COALESCE(SUM(completion_tokens),0),
		       COALESCE(MAX(context_window), 128000)
		FROM token_usage_ledger
		`+where+`
		GROUP BY usage_id
		ORDER BY usage_id ASC
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []UsageAggregate
	for rows.Next() {
		var a UsageAggregate
		if err := rows.Scan(
			&a.UsageID, &a.Calls, &a.PromptTokens, &a.CachedTokens,
			&a.MissTokens, &a.CompletionTokens, &a.ContextWindow,
		); err != nil {
			return nil, err
		}
		if a.PromptTokens > 0 {
			a.CacheHitRatio = float64(a.CachedTokens) / float64(a.PromptTokens)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Fill last-call fields per usage_id.
	for i := range out {
		var lp, lc, lm, lcomp int
		var lttft int64
		var lwin int
		var qErr error
		if tid != "" {
			qErr = rdb.QueryRow(`
				SELECT prompt_tokens, cached_tokens, miss_tokens, completion_tokens, ttft_ms, context_window
				FROM token_usage_ledger
				WHERE thread_id = ? AND usage_id = ?
				ORDER BY id DESC LIMIT 1
			`, tid, out[i].UsageID).Scan(&lp, &lc, &lm, &lcomp, &lttft, &lwin)
		} else {
			qErr = rdb.QueryRow(`
				SELECT prompt_tokens, cached_tokens, miss_tokens, completion_tokens, ttft_ms, context_window
				FROM token_usage_ledger
				WHERE usage_id = ?
				ORDER BY id DESC LIMIT 1
			`, out[i].UsageID).Scan(&lp, &lc, &lm, &lcomp, &lttft, &lwin)
		}
		if qErr == nil {
			out[i].LastTurnTokens = lp + lcomp
			out[i].LastCacheHit = lc
			out[i].LastCacheMiss = lm
			out[i].LastTTFTMs = lttft
			if lwin > 0 {
				out[i].ContextWindow = lwin
				out[i].ContextPressure = float64(out[i].LastTurnTokens) / float64(lwin)
			}
		}
	}
	return out, nil
}

// RecordStepToolTrace persists one tool execution trace into .tether/telemetry.db.
func (e *Engine) RecordStepToolTrace(tr StepToolTrace) error {
	if e == nil || e.TelemetryMode() != TelemetryModeFull {
		return nil
	}
	wdb, err := e.TelemetryWriteDB()
	if err != nil {
		return err
	}
	if strings.TrimSpace(tr.ThreadID) == "" {
		tr.ThreadID = e.SessionID
	}
	dedupInt, errInt, roInt := 0, 0, 0
	if tr.WasDedupSkip {
		dedupInt = 1
	}
	if tr.IsError {
		errInt = 1
	}
	if tr.IsReadOnly {
		roInt = 1
	}
	_, err = wdb.Exec(`
		INSERT INTO step_tool_traces (
			thread_id, crew_id, turn_id, step, event_seq, tool_name, rel_path,
			start_line, end_line, args_hash, output_bytes, output_tokens_est,
			saved_tokens_est, was_dedup_skip, is_error, is_readonly, duration_ms
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, tr.ThreadID, tr.CrewID, tr.TurnID, tr.Step, tr.EventSeq, tr.ToolName, tr.RelPath,
		tr.StartLine, tr.EndLine, tr.ArgsHash, tr.OutputBytes, tr.OutputTokensEst,
		tr.SavedTokensEst, dedupInt, errInt, roInt, tr.DurationMs)
	return err
}

// ListStepTraces returns recent tool traces for threadID (optionally filtered by turnID), newest-first.
func (e *Engine) ListStepTraces(threadID, turnID string, limit int) ([]StepToolTrace, error) {
	if e == nil {
		return nil, nil
	}
	rdb, err := e.TelemetryReadDB()
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 300 {
		limit = 300
	}
	tid := strings.TrimSpace(threadID)
	turn := strings.TrimSpace(turnID)
	var rows *sql.Rows
	switch {
	case tid != "" && turn != "":
		rows, err = rdb.Query(`
			SELECT id, thread_id, crew_id, turn_id, step, event_seq, tool_name, rel_path,
			       start_line, end_line, args_hash, output_bytes, output_tokens_est,
			       saved_tokens_est, was_dedup_skip, is_error, is_readonly, duration_ms, COALESCE(created_at, '')
			FROM step_tool_traces
			WHERE thread_id = ? AND turn_id = ?
			ORDER BY id DESC LIMIT ?
		`, tid, turn, limit)
	case tid != "":
		rows, err = rdb.Query(`
			SELECT id, thread_id, crew_id, turn_id, step, event_seq, tool_name, rel_path,
			       start_line, end_line, args_hash, output_bytes, output_tokens_est,
			       saved_tokens_est, was_dedup_skip, is_error, is_readonly, duration_ms, COALESCE(created_at, '')
			FROM step_tool_traces
			WHERE thread_id = ?
			ORDER BY id DESC LIMIT ?
		`, tid, limit)
	default:
		rows, err = rdb.Query(`
			SELECT id, thread_id, crew_id, turn_id, step, event_seq, tool_name, rel_path,
			       start_line, end_line, args_hash, output_bytes, output_tokens_est,
			       saved_tokens_est, was_dedup_skip, is_error, is_readonly, duration_ms, COALESCE(created_at, '')
			FROM step_tool_traces
			ORDER BY id DESC LIMIT ?
		`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []StepToolTrace
	for rows.Next() {
		var t StepToolTrace
		var dedupInt, errInt, roInt int
		if err := rows.Scan(
			&t.ID, &t.ThreadID, &t.CrewID, &t.TurnID, &t.Step, &t.EventSeq, &t.ToolName, &t.RelPath,
			&t.StartLine, &t.EndLine, &t.ArgsHash, &t.OutputBytes, &t.OutputTokensEst,
			&t.SavedTokensEst, &dedupInt, &errInt, &roInt, &t.DurationMs, &t.CreatedAt,
		); err != nil {
			return nil, err
		}
		t.WasDedupSkip = dedupInt != 0
		t.IsError = errInt != 0
		t.IsReadOnly = roInt != 0
		out = append(out, t)
	}
	return out, rows.Err()
}

// TopToolStats returns per-tool token burn and dedup savings ordered by output token footprint.
func (e *Engine) TopToolStats(threadID string, limit int) ([]ToolCostStat, error) {
	if e == nil {
		return nil, nil
	}
	rdb, err := e.TelemetryReadDB()
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 15
	}
	tid := strings.TrimSpace(threadID)
	var rows *sql.Rows
	if tid != "" {
		rows, err = rdb.Query(`
			SELECT tool_name, COUNT(*), COALESCE(SUM(was_dedup_skip),0), COALESCE(SUM(is_error),0),
			       COALESCE(SUM(output_bytes),0), COALESCE(SUM(output_tokens_est),0), COALESCE(SUM(saved_tokens_est),0)
			FROM step_tool_traces
			WHERE thread_id = ?
			GROUP BY tool_name
			ORDER BY SUM(output_tokens_est) DESC, COUNT(*) DESC
			LIMIT ?
		`, tid, limit)
	} else {
		rows, err = rdb.Query(`
			SELECT tool_name, COUNT(*), COALESCE(SUM(was_dedup_skip),0), COALESCE(SUM(is_error),0),
			       COALESCE(SUM(output_bytes),0), COALESCE(SUM(output_tokens_est),0), COALESCE(SUM(saved_tokens_est),0)
			FROM step_tool_traces
			GROUP BY tool_name
			ORDER BY SUM(output_tokens_est) DESC, COUNT(*) DESC
			LIMIT ?
		`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ToolCostStat
	for rows.Next() {
		var s ToolCostStat
		if err := rows.Scan(&s.ToolName, &s.Calls, &s.DedupSkips, &s.ErrorCount, &s.OutputBytes, &s.OutputTokensEst, &s.SavedTokensEst); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// TopHotFiles returns the most frequently inspected files in threadID (callers must filter through AuthorizePath).
func (e *Engine) TopHotFiles(threadID string, limit int) ([]HotFileStat, error) {
	if e == nil {
		return nil, nil
	}
	rdb, err := e.TelemetryReadDB()
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 15
	}
	tid := strings.TrimSpace(threadID)
	var rows *sql.Rows
	if tid != "" {
		rows, err = rdb.Query(`
			SELECT rel_path, COUNT(*), COALESCE(SUM(was_dedup_skip),0),
			       COALESCE(SUM(output_tokens_est),0), COALESCE(SUM(saved_tokens_est),0)
			FROM step_tool_traces
			WHERE thread_id = ? AND rel_path <> ''
			GROUP BY rel_path
			ORDER BY COUNT(*) DESC, SUM(output_tokens_est) DESC
			LIMIT ?
		`, tid, limit)
	} else {
		rows, err = rdb.Query(`
			SELECT rel_path, COUNT(*), COALESCE(SUM(was_dedup_skip),0),
			       COALESCE(SUM(output_tokens_est),0), COALESCE(SUM(saved_tokens_est),0)
			FROM step_tool_traces
			WHERE rel_path <> ''
			GROUP BY rel_path
			ORDER BY COUNT(*) DESC, SUM(output_tokens_est) DESC
			LIMIT ?
		`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []HotFileStat
	for rows.Next() {
		var h HotFileStat
		if err := rows.Scan(&h.RelPath, &h.InspectCalls, &h.DedupSkips, &h.OutputTokensEst, &h.SavedTokensEst); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// UpsertInspectedFile records or increments an inspected file/range for epoch-aware anti-re-read.
func (e *Engine) UpsertInspectedFile(rec InspectedFileRecord) error {
	if e == nil || e.TelemetryMode() == TelemetryModeOff {
		return nil
	}
	rec.RelPath = filepath.ToSlash(strings.TrimSpace(rec.RelPath))
	if rec.RelPath == "" {
		return nil
	}
	if strings.TrimSpace(rec.ThreadID) == "" {
		rec.ThreadID = e.SessionID
	}
	wdb, err := e.TelemetryWriteDB()
	if err != nil {
		return err
	}
	_, err = wdb.Exec(`
		INSERT INTO thread_inspected_files (
			thread_id, rel_path, start_line, end_line, content_sha256,
			last_turn_id, last_step, last_condense_epoch, inspect_count, summary_note, invalidated, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, 0, CURRENT_TIMESTAMP)
		ON CONFLICT(thread_id, rel_path, start_line, end_line) DO UPDATE SET
			content_sha256 = excluded.content_sha256,
			last_turn_id = excluded.last_turn_id,
			last_step = excluded.last_step,
			last_condense_epoch = excluded.last_condense_epoch,
			inspect_count = thread_inspected_files.inspect_count + 1,
			summary_note = CASE WHEN excluded.summary_note <> '' THEN excluded.summary_note ELSE thread_inspected_files.summary_note END,
			invalidated = 0,
			updated_at = CURRENT_TIMESTAMP
	`, rec.ThreadID, rec.RelPath, rec.StartLine, rec.EndLine, rec.ContentSHA256,
		rec.LastTurnID, rec.LastStep, rec.LastCondenseEpoch, rec.SummaryNote)
	return err
}

// GetInspectedFile looks up a previously inspected file range for threadID.
func (e *Engine) GetInspectedFile(threadID, relPath string, startLine, endLine int) (InspectedFileRecord, bool, error) {
	if e == nil || e.TelemetryMode() == TelemetryModeOff {
		return InspectedFileRecord{}, false, nil
	}
	relPath = filepath.ToSlash(strings.TrimSpace(relPath))
	if relPath == "" {
		return InspectedFileRecord{}, false, nil
	}
	if strings.TrimSpace(threadID) == "" {
		threadID = e.SessionID
	}
	rdb, err := e.TelemetryReadDB()
	if err != nil {
		return InspectedFileRecord{}, false, err
	}
	var r InspectedFileRecord
	var inv int
	err = rdb.QueryRow(`
		SELECT thread_id, rel_path, start_line, end_line, content_sha256,
		       last_turn_id, last_step, last_condense_epoch, inspect_count,
		       summary_note, invalidated, COALESCE(updated_at, '')
		FROM thread_inspected_files
		WHERE thread_id = ? AND rel_path = ? AND start_line = ? AND end_line = ?
	`, threadID, relPath, startLine, endLine).Scan(
		&r.ThreadID, &r.RelPath, &r.StartLine, &r.EndLine, &r.ContentSHA256,
		&r.LastTurnID, &r.LastStep, &r.LastCondenseEpoch, &r.InspectCount,
		&r.SummaryNote, &inv, &r.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return InspectedFileRecord{}, false, nil
	}
	if err != nil {
		return InspectedFileRecord{}, false, err
	}
	r.Invalidated = inv != 0
	return r, true, nil
}

// ListInspectedFiles lists active inspected files for threadID (used by DB-enriched condensation).
func (e *Engine) ListInspectedFiles(threadID string, limit int) ([]InspectedFileRecord, error) {
	if e == nil || e.TelemetryMode() == TelemetryModeOff {
		return nil, nil
	}
	if strings.TrimSpace(threadID) == "" {
		threadID = e.SessionID
	}
	if limit <= 0 {
		limit = 40
	}
	rdb, err := e.TelemetryReadDB()
	if err != nil {
		return nil, err
	}
	rows, err := rdb.Query(`
		SELECT thread_id, rel_path, start_line, end_line, content_sha256,
		       last_turn_id, last_step, last_condense_epoch, inspect_count,
		       summary_note, invalidated, COALESCE(updated_at, '')
		FROM thread_inspected_files
		WHERE thread_id = ? AND invalidated = 0
		ORDER BY updated_at DESC
		LIMIT ?
	`, threadID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []InspectedFileRecord
	for rows.Next() {
		var r InspectedFileRecord
		var inv int
		if err := rows.Scan(
			&r.ThreadID, &r.RelPath, &r.StartLine, &r.EndLine, &r.ContentSHA256,
			&r.LastTurnID, &r.LastStep, &r.LastCondenseEpoch, &r.InspectCount,
			&r.SummaryNote, &inv, &r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		r.Invalidated = inv != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// InvalidateInspectedFile marks cached read records for relPath stale after an edit/write/restore.
func (e *Engine) InvalidateInspectedFile(threadID, relPath string) error {
	if e == nil || e.TelemetryMode() == TelemetryModeOff {
		return nil
	}
	relPath = filepath.ToSlash(strings.TrimSpace(relPath))
	if relPath == "" {
		return nil
	}
	wdb, err := e.TelemetryWriteDB()
	if err != nil {
		return err
	}
	if strings.TrimSpace(threadID) != "" {
		_, err = wdb.Exec(`
			UPDATE thread_inspected_files
			SET invalidated = 1, updated_at = CURRENT_TIMESTAMP
			WHERE thread_id = ? AND rel_path = ?
		`, strings.TrimSpace(threadID), relPath)
		return err
	}
	_, err = wdb.Exec(`
		UPDATE thread_inspected_files
		SET invalidated = 1, updated_at = CURRENT_TIMESTAMP
		WHERE rel_path = ?
	`, relPath)
	return err
}

// LoadTurnRuntimeState restores persisted Runner guard/notice state for (threadID, crewID).
func (e *Engine) LoadTurnRuntimeState(threadID, crewID string) (TurnRuntimeState, bool, error) {
	if e == nil || e.TelemetryMode() == TelemetryModeOff {
		return TurnRuntimeState{}, false, nil
	}
	if strings.TrimSpace(threadID) == "" {
		threadID = e.SessionID
	}
	rdb, err := e.TelemetryReadDB()
	if err != nil {
		return TurnRuntimeState{}, false, err
	}
	var st TurnRuntimeState
	var noticesRaw string
	err = rdb.QueryRow(`
		SELECT thread_id, crew_id, condense_epoch, last_prompt_mode, last_todo_digest,
		       pending_notices_json, stuck_streak_sig, stuck_streak_count, readonly_steps,
		       warm_cache_last_at, warm_cache_pings, COALESCE(updated_at, '')
		FROM turn_runtime_state
		WHERE thread_id = ? AND crew_id = ?
	`, strings.TrimSpace(threadID), strings.TrimSpace(crewID)).Scan(
		&st.ThreadID, &st.CrewID, &st.CondenseEpoch, &st.LastPromptMode, &st.LastTodoDigest,
		&noticesRaw, &st.StuckStreakSig, &st.StuckStreakCount, &st.ReadOnlySteps,
		&st.WarmCacheLastAt, &st.WarmCachePings, &st.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return TurnRuntimeState{}, false, nil
	}
	if err != nil {
		return TurnRuntimeState{}, false, err
	}
	if strings.TrimSpace(noticesRaw) != "" {
		_ = json.Unmarshal([]byte(noticesRaw), &st.PendingNotices)
	}
	return st, true, nil
}

// SaveTurnRuntimeState persists Runner guard/notice/epoch state for (threadID, crewID).
func (e *Engine) SaveTurnRuntimeState(st TurnRuntimeState) error {
	if e == nil || e.TelemetryMode() == TelemetryModeOff {
		return nil
	}
	if strings.TrimSpace(st.ThreadID) == "" {
		st.ThreadID = e.SessionID
	}
	wdb, err := e.TelemetryWriteDB()
	if err != nil {
		return err
	}
	noticesJSON := "[]"
	if len(st.PendingNotices) > 0 {
		if b, merr := json.Marshal(st.PendingNotices); merr == nil {
			noticesJSON = string(b)
		}
	}
	_, err = wdb.Exec(`
		INSERT INTO turn_runtime_state (
			thread_id, crew_id, condense_epoch, last_prompt_mode, last_todo_digest,
			pending_notices_json, stuck_streak_sig, stuck_streak_count, readonly_steps,
			warm_cache_last_at, warm_cache_pings, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(thread_id, crew_id) DO UPDATE SET
			condense_epoch = excluded.condense_epoch,
			last_prompt_mode = excluded.last_prompt_mode,
			last_todo_digest = excluded.last_todo_digest,
			pending_notices_json = excluded.pending_notices_json,
			stuck_streak_sig = excluded.stuck_streak_sig,
			stuck_streak_count = excluded.stuck_streak_count,
			readonly_steps = excluded.readonly_steps,
			warm_cache_last_at = excluded.warm_cache_last_at,
			warm_cache_pings = excluded.warm_cache_pings,
			updated_at = CURRENT_TIMESTAMP
	`, strings.TrimSpace(st.ThreadID), strings.TrimSpace(st.CrewID), st.CondenseEpoch,
		st.LastPromptMode, st.LastTodoDigest, noticesJSON, st.StuckStreakSig,
		st.StuckStreakCount, st.ReadOnlySteps, st.WarmCacheLastAt, st.WarmCachePings)
	return err
}

// UpsertTurnSnapshot indexes snapshot metadata for a mutated file and invalidates cached reads.
func (e *Engine) UpsertTurnSnapshot(rec TurnSnapshotRecord) error {
	if e == nil || e.TelemetryMode() == TelemetryModeOff {
		return nil
	}
	rec.RelPath = filepath.ToSlash(strings.TrimSpace(rec.RelPath))
	if strings.TrimSpace(rec.TurnID) == "" || rec.RelPath == "" {
		return nil
	}
	wdb, err := e.TelemetryWriteDB()
	if err != nil {
		return err
	}
	_, err = wdb.Exec(`
		INSERT INTO turn_snapshots (turn_id, thread_id, crew_id, rel_path, state, pre_hash, post_hash, lines_added, lines_removed)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(turn_id, rel_path) DO UPDATE SET
			thread_id = CASE WHEN excluded.thread_id <> '' THEN excluded.thread_id ELSE turn_snapshots.thread_id END,
			crew_id = CASE WHEN excluded.crew_id <> '' THEN excluded.crew_id ELSE turn_snapshots.crew_id END,
			state = excluded.state,
			pre_hash = CASE WHEN excluded.pre_hash <> '' THEN excluded.pre_hash ELSE turn_snapshots.pre_hash END,
			post_hash = excluded.post_hash,
			lines_added = excluded.lines_added,
			lines_removed = excluded.lines_removed
	`, rec.TurnID, rec.ThreadID, rec.CrewID, rec.RelPath, rec.State, rec.PreHash, rec.PostHash, rec.LinesAdded, rec.LinesRemoved)
	if err == nil {
		_ = e.InvalidateInspectedFile(rec.ThreadID, rec.RelPath)
	}
	return err
}

// ListTurnSnapshots returns recent indexed file mutations for threadID (or all threads if empty).
func (e *Engine) ListTurnSnapshots(threadID string, limit int) ([]TurnSnapshotRecord, error) {
	if e == nil {
		return nil, nil
	}
	rdb, err := e.TelemetryReadDB()
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	tid := strings.TrimSpace(threadID)
	var rows *sql.Rows
	if tid != "" {
		rows, err = rdb.Query(`
			SELECT turn_id, thread_id, crew_id, rel_path, state, pre_hash, post_hash,
			       lines_added, lines_removed, COALESCE(created_at, '')
			FROM turn_snapshots
			WHERE thread_id = ?
			ORDER BY created_at DESC
			LIMIT ?
		`, tid, limit)
	} else {
		rows, err = rdb.Query(`
			SELECT turn_id, thread_id, crew_id, rel_path, state, pre_hash, post_hash,
			       lines_added, lines_removed, COALESCE(created_at, '')
			FROM turn_snapshots
			ORDER BY created_at DESC
			LIMIT ?
		`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TurnSnapshotRecord
	for rows.Next() {
		var r TurnSnapshotRecord
		if err := rows.Scan(
			&r.TurnID, &r.ThreadID, &r.CrewID, &r.RelPath, &r.State,
			&r.PreHash, &r.PostHash, &r.LinesAdded, &r.LinesRemoved, &r.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PruneTelemetry applies dual-cap retention (TTL days AND max rows per thread) to .tether/telemetry.db.
// Safe to call lazily at idle/startup or via UI Prune button; never invoked inside `tether hook`.
func (e *Engine) PruneTelemetry(retentionDays, maxRowsPerThread int) (int64, error) {
	if e == nil {
		return 0, nil
	}
	if retentionDays <= 0 {
		retentionDays = DefaultTelemetryRetentionDays
	}
	if maxRowsPerThread <= 0 {
		maxRowsPerThread = DefaultTelemetryMaxRowsPerThread
	}
	wdb, err := e.TelemetryWriteDB()
	if err != nil {
		return 0, err
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays).Format("2006-01-02 15:04:05")
	var deleted int64

	for _, tbl := range []string{"token_usage_ledger", "step_tool_traces", "turn_snapshots"} {
		res, err := wdb.Exec(fmt.Sprintf(`DELETE FROM %s WHERE created_at < ?`, tbl), cutoff)
		if err != nil {
			return deleted, err
		}
		n, _ := res.RowsAffected()
		deleted += n
	}

	// Enforce per-thread row ceiling on high-volume trace/ledger tables.
	for _, tbl := range []string{"step_tool_traces", "token_usage_ledger"} {
		rows, err := wdb.Query(fmt.Sprintf(`SELECT thread_id FROM %s GROUP BY thread_id HAVING COUNT(*) > ?`, tbl), maxRowsPerThread)
		if err != nil {
			return deleted, err
		}
		var over []string
		for rows.Next() {
			var tid string
			if err := rows.Scan(&tid); err == nil {
				over = append(over, tid)
			}
		}
		_ = rows.Close()
		for _, tid := range over {
			res, derr := wdb.Exec(fmt.Sprintf(`
				DELETE FROM %s
				WHERE thread_id = ?
				  AND id NOT IN (SELECT id FROM %s WHERE thread_id = ? ORDER BY id DESC LIMIT ?)
			`, tbl, tbl), tid, tid, maxRowsPerThread)
			if derr != nil {
				return deleted, derr
			}
			n, _ := res.RowsAffected()
			deleted += n
		}
	}
	if deleted > 0 {
		_, _ = wdb.Exec("PRAGMA wal_checkpoint(PASSIVE);")
	}
	return deleted, nil
}

// GetTelemetryDBStats gathers storage sizes and row counts across session.db, telemetry.db, and cache.db.
func (e *Engine) GetTelemetryDBStats() (TelemetryDBStats, error) {
	stats := TelemetryDBStats{TelemetryMode: TelemetryModeFull}
	if e == nil {
		return stats, nil
	}
	stats.TelemetryMode = e.TelemetryMode()
	tetherDir := filepath.Join(e.Workspace, ".tether")
	fileSize := func(name string) int64 {
		if fi, err := os.Stat(filepath.Join(tetherDir, name)); err == nil {
			return fi.Size()
		}
		return 0
	}
	stats.SessionDBBytes = fileSize("session.db")
	stats.SessionWALBytes = fileSize("session.db-wal")
	stats.TelemetryDBBytes = fileSize("telemetry.db")
	stats.TelemetryWALBytes = fileSize("telemetry.db-wal")
	stats.CacheDBBytes = fileSize("cache.db")
	stats.CacheWALBytes = fileSize("cache.db-wal")

	if e.readDB != nil {
		_ = e.readDB.QueryRow(`SELECT COUNT(*) FROM conversation_events`).Scan(&stats.ConversationEvents)
		_ = e.readDB.QueryRow(`SELECT COUNT(*) FROM conversation_events WHERE visibility = 'visible'`).Scan(&stats.VisibleEvents)
		_ = e.readDB.QueryRow(`SELECT COUNT(*) FROM decisions`).Scan(&stats.DecisionsCount)
		_ = e.readDB.QueryRow(`SELECT COUNT(*) FROM learned_patterns`).Scan(&stats.PatternsCount)
		_ = e.readDB.QueryRow(`SELECT COUNT(*) FROM session_context`).Scan(&stats.SessionContextRows)
	}
	if rdb, err := e.TelemetryReadDB(); err == nil && rdb != nil {
		_ = rdb.QueryRow(`SELECT COUNT(*) FROM token_usage_ledger`).Scan(&stats.UsageLedgerRows)
		_ = rdb.QueryRow(`SELECT COUNT(*) FROM step_tool_traces`).Scan(&stats.StepTraceRows)
		_ = rdb.QueryRow(`SELECT COUNT(*) FROM thread_inspected_files WHERE invalidated = 0`).Scan(&stats.InspectedFileRows)
		_ = rdb.QueryRow(`SELECT COALESCE(SUM(saved_tokens_est), 0) FROM step_tool_traces`).Scan(&stats.TotalSavedTokensEst)
	}
	return stats, nil
}
