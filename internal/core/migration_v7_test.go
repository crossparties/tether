package core

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crossparties/tether/internal/pagination"
)

func TestMigrateV6ToV7BackfillsVisibilityLeasesAndMemoryFTS(t *testing.T) {
	dir := t.TempDir()
	tetherDir := filepath.Join(dir, ".tether")
	if err := os.MkdirAll(tetherDir, 0755); err != nil {
		t.Fatalf("mkdir .tether: %v", err)
	}
	dbPath := filepath.Join(tetherDir, "session.db")
	db, err := sql.Open("sqlite", sqliteDSN(dbPath, false))
	if err != nil {
		t.Fatalf("open seed v6 db: %v", err)
	}

	v6DDL := `
	CREATE TABLE sessions (id TEXT PRIMARY KEY, status TEXT DEFAULT 'active', mode TEXT DEFAULT 'code', git_branch TEXT DEFAULT 'default', summary TEXT DEFAULT '', created_at DATETIME DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);
	CREATE TABLE session_context (id INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT, agent TEXT DEFAULT '', role TEXT, content TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP);
	CREATE TABLE project_settings (key TEXT PRIMARY KEY, value TEXT, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);
	CREATE TABLE decisions (id INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT, git_branch TEXT DEFAULT 'default', topic TEXT, decision TEXT, reason TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP);
	CREATE TABLE learned_patterns (id INTEGER PRIMARY KEY AUTOINCREMENT, pattern_type TEXT, description TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP);
	CREATE TABLE todos (id INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT, git_branch TEXT DEFAULT 'default', description TEXT, details TEXT DEFAULT '', status TEXT DEFAULT 'pending', version INTEGER DEFAULT 1, created_at DATETIME DEFAULT CURRENT_TIMESTAMP, completed_at DATETIME);
	CREATE TABLE approval_grants (id INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT NOT NULL, path_scope TEXT NOT NULL, kind TEXT NOT NULL DEFAULT 'path', created_at DATETIME DEFAULT CURRENT_TIMESTAMP, expires_at DATETIME);
	CREATE TABLE conversation_threads (id TEXT PRIMARY KEY, workspace TEXT NOT NULL DEFAULT '', git_branch TEXT NOT NULL DEFAULT 'default', title TEXT NOT NULL DEFAULT '', mode TEXT NOT NULL DEFAULT 'code', pinned_key_id TEXT NOT NULL DEFAULT '', created_at DATETIME DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);
	CREATE TABLE conversation_events (id INTEGER PRIMARY KEY AUTOINCREMENT, thread_id TEXT NOT NULL, crew_id TEXT NOT NULL DEFAULT '', seq INTEGER NOT NULL, role TEXT NOT NULL, usage_id TEXT NOT NULL DEFAULT 'main', payload_json TEXT NOT NULL DEFAULT '{}', token_est INTEGER NOT NULL DEFAULT 0, created_at DATETIME DEFAULT CURRENT_TIMESTAMP);
	CREATE TABLE crew_sessions (id TEXT PRIMARY KEY, parent_thread_id TEXT NOT NULL DEFAULT '', name TEXT NOT NULL DEFAULT '', skill_name TEXT NOT NULL DEFAULT '', purpose_category TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'active', lease_files_json TEXT NOT NULL DEFAULT '[]', lease_expires_at DATETIME, summary TEXT NOT NULL DEFAULT '', created_at DATETIME DEFAULT CURRENT_TIMESTAMP, closed_at DATETIME);
	CREATE TABLE mounted_files (rel_path TEXT PRIMARY KEY, access_mode TEXT NOT NULL DEFAULT 'guarded', source TEXT NOT NULL DEFAULT 'rule', updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);
	CREATE TABLE mount_ignore_rules (id INTEGER PRIMARY KEY AUTOINCREMENT, pattern TEXT NOT NULL, is_regex INTEGER NOT NULL DEFAULT 0, is_builtin INTEGER NOT NULL DEFAULT 0, enabled INTEGER NOT NULL DEFAULT 1, created_at DATETIME DEFAULT CURRENT_TIMESTAMP);
	CREATE TABLE api_keys_meta (key_id TEXT PRIMARY KEY, provider TEXT NOT NULL DEFAULT '', label TEXT NOT NULL DEFAULT '', avg_ttft_ms INTEGER NOT NULL DEFAULT 0, tool_error_rate REAL NOT NULL DEFAULT 0.0, cache_hit_ratio REAL NOT NULL DEFAULT 0.0, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);

	INSERT INTO sessions (id, status, mode, git_branch) VALUES ('sess-v6', 'active', 'plan', 'default');
	INSERT INTO conversation_threads (id, workspace, git_branch, title, mode) VALUES ('sess-v6', 'ws', 'main', 'Main', 'code');
	INSERT INTO decisions (session_id, git_branch, topic, decision, reason) VALUES ('sess-v6', 'default', 'sqlite', 'split telemetry db', 'avoid WAL bloat');
	INSERT INTO learned_patterns (pattern_type, description) VALUES ('gotcha', 'always filter visibility in Clean mode');
	INSERT INTO crew_sessions (id, parent_thread_id, name, status, lease_files_json, lease_expires_at) VALUES ('crew-1', 'sess-v6', 'worker', 'active', '["internal/core/engine.go"]', '2099-01-01T00:00:00Z');

	INSERT INTO conversation_events (thread_id, crew_id, seq, role, usage_id, payload_json, token_est) VALUES
		('sess-v6', '', 1, 'user', 'main', '{"role":"user","content":"audit db"}', 10),
		('sess-v6', '', 2, 'assistant', 'main', '{"role":"assistant","content":"","tool_calls":[{"id":"c1","function":{"name":"read_file"}}]}', 20),
		('sess-v6', '', 3, 'tool', 'main', '{"role":"tool","tool_call_id":"c1","content":"huge output"}', 500),
		('sess-v6', '', 4, 'assistant', 'main', '{"role":"assistant","compressed":true,"content":"final compressed answer"}', 100),
		('sess-v6', '', 5, 'condensation', 'condenser', '{"reason":"manual","summary":"compacted"}', 50);

	PRAGMA user_version = 6;
	`
	if _, err := db.Exec(v6DDL); err != nil {
		db.Close()
		t.Fatalf("seed v6: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close seed v6: %v", err)
	}

	eng, err := NewEngine(dir)
	if err != nil {
		t.Fatalf("NewEngine v6->v7: %v", err)
	}
	defer eng.Close()

	// 1. Visible-only pagination skips silent assistant, tool, and condensation rows.
	visPage, err := eng.ListThreadEventsPageWithFilter("sess-v6", "", "visible", pagination.CursorRequest{Limit: 20})
	if err != nil {
		t.Fatalf("ListThreadEventsPageWithFilter visible: %v", err)
	}
	if len(visPage.Items) != 2 {
		t.Fatalf("expected 2 visible events (seq 1 & 4), got %d: %+v", len(visPage.Items), visPage.Items)
	}
	if visPage.Items[0].Seq != 1 || visPage.Items[1].Seq != 4 {
		t.Fatalf("unexpected visible seqs: %d, %d", visPage.Items[0].Seq, visPage.Items[1].Seq)
	}

	// 2. conversation_threads.session_id backfilled and mode synced by SetMode.
	th, err := eng.GetThread("sess-v6")
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	if th.SessionID != "sess-v6" {
		t.Fatalf("expected backfilled session_id=sess-v6, got %q", th.SessionID)
	}
	if err := eng.SetMode("code"); err != nil {
		t.Fatalf("SetMode: %v", err)
	}
	th2, err := eng.GetThread("sess-v6")
	if err != nil || th2.Mode != "code" {
		t.Fatalf("expected synced thread mode=code, got %q (err=%v)", th2.Mode, err)
	}

	// 3. crew_leases backfilled from active crew_sessions.
	var leasedCrew string
	if err := eng.ReadDB().QueryRow(`SELECT crew_id FROM crew_leases WHERE rel_path = 'internal/core/engine.go'`).Scan(&leasedCrew); err != nil || leasedCrew != "crew-1" {
		t.Fatalf("expected backfilled crew_leases row for crew-1, got %q (err=%v)", leasedCrew, err)
	}

	// 4. memory_fts backfilled and searchable.
	hits, err := eng.SearchMemory("telemetry WAL", 5)
	if err != nil || len(hits) == 0 || hits[0].Kind != "decision" {
		t.Fatalf("expected memory_fts decision hit, got %+v (err=%v)", hits, err)
	}
}

func TestVisibleFilterBypassesToolSpamAndPreservesLoadThread(t *testing.T) {
	eng := newTestEngine(t)
	th, err := eng.CreateThread("th-spam", "Spam Check", "code")
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	// 2 visible conversation pairs separated by 120 process tool events.
	if _, err := eng.AppendThreadEvent(ConversationEvent{
		ThreadID: th.ID, TurnID: "turn-1", Role: "user", Visibility: "visible", Channel: "chat",
		PayloadJSON: `{"role":"user","content":"first question"}`,
	}); err != nil {
		t.Fatalf("append user 1: %v", err)
	}
	for i := 0; i < 60; i++ {
		if _, err := eng.AppendThreadEvent(ConversationEvent{
			ThreadID: th.ID, TurnID: "turn-1", Role: "assistant", Visibility: "process", Channel: "background",
			PayloadJSON: `{"role":"assistant","content":"","tool_calls":[{"id":"tc","function":{"name":"read_file"}}]}`,
		}); err != nil {
			t.Fatalf("append silent asst: %v", err)
		}
		if _, err := eng.AppendThreadEvent(ConversationEvent{
			ThreadID: th.ID, TurnID: "turn-1", Role: "tool", Visibility: "process", Channel: "background",
			ToolName: "read_file", TargetPath: "internal/core/engine.go",
			PayloadJSON: fmt.Sprintf(`{"role":"tool","tool_call_id":"tc","content":"chunk %d"}`, i),
		}); err != nil {
			t.Fatalf("append tool: %v", err)
		}
	}
	if _, err := eng.AppendThreadEvent(ConversationEvent{
		ThreadID: th.ID, TurnID: "turn-1", Role: "assistant", Visibility: "visible", Channel: "chat",
		PayloadJSON: `{"role":"assistant","content":"first final answer"}`,
	}); err != nil {
		t.Fatalf("append asst 1: %v", err)
	}
	// Oversized visible assistant (>16KB) must still preserve visibility after boundEventPayloadJSON.
	bigContent := strings.Repeat("x", 20*1024)
	bigPayload, _ := json.Marshal(map[string]any{
		"role": "assistant", "visibility": "visible", "channel": "chat", "content": bigContent,
	})
	if _, err := eng.AppendThreadEvent(ConversationEvent{
		ThreadID: th.ID, TurnID: "turn-2", Role: "assistant", Visibility: "visible", Channel: "chat",
		PayloadJSON: string(bigPayload),
	}); err != nil {
		t.Fatalf("append oversized asst: %v", err)
	}

	// Clean UI page (limit 20) must return all 3 visible messages instead of 20 tool spam rows.
	vis, err := eng.ListThreadEventsPageWithFilter(th.ID, "", "visible", pagination.CursorRequest{Limit: 20})
	if err != nil {
		t.Fatalf("visible page: %v", err)
	}
	if len(vis.Items) != 3 || vis.Meta.Total != 3 {
		t.Fatalf("expected 3 visible events, got len=%d total=%d", len(vis.Items), vis.Meta.Total)
	}

	// ListTurnEvents returns all events belonging to turn-1.
	turnEvs, err := eng.ListTurnEvents(th.ID, "", "turn-1")
	if err != nil {
		t.Fatalf("ListTurnEvents: %v", err)
	}
	if len(turnEvs) != 122 {
		t.Fatalf("expected 122 turn-1 events, got %d", len(turnEvs))
	}

	// LLM LoadThread still receives all 123 events in monotonic seq order.
	loaded, err := eng.ListThreadEventsForLoad(th.ID, "", 500)
	if err != nil || len(loaded) != 123 {
		t.Fatalf("ListThreadEventsForLoad = %d (err=%v), want 123", len(loaded), err)
	}
}

func TestTelemetryDBLifecycleLedgerDedupAndPrune(t *testing.T) {
	eng := newTestEngine(t)

	// Record main + btw token usage.
	if err := eng.RecordTokenUsage(TokenUsageRecord{
		ThreadID: eng.SessionID, TurnID: "turn-1", Step: 1, UsageID: "main", KeyID: "deepseek-abc",
		Provider: "deepseek", Model: "deepseek-chat", PromptTokens: 4000, CachedTokens: 3200,
		MissTokens: 800, CompletionTokens: 300, TTFTMs: 250, ContextWindow: 128000,
		AnatomyJSON: `{"sys":800,"repomap":900,"tools":700,"chat":600,"tool_out":1000,"condense":0}`,
	}); err != nil {
		t.Fatalf("RecordTokenUsage main: %v", err)
	}
	if err := eng.RecordTokenUsage(TokenUsageRecord{
		ThreadID: eng.SessionID, TurnID: "btw-1", Step: 1, UsageID: "btw", KeyID: "deepseek-abc",
		Provider: "deepseek", Model: "deepseek-chat", PromptTokens: 600, CachedTokens: 0,
		MissTokens: 600, CompletionTokens: 120, TTFTMs: 180, ContextWindow: 128000,
	}); err != nil {
		t.Fatalf("RecordTokenUsage btw: %v", err)
	}

	agg, err := eng.AggregateTokenUsage(eng.SessionID)
	if err != nil || len(agg) != 2 {
		t.Fatalf("AggregateTokenUsage = %+v (err=%v), want 2 entries", agg, err)
	}
	wf, err := eng.ListTokenWaterfall(eng.SessionID, 10)
	if err != nil || len(wf) != 2 {
		t.Fatalf("ListTokenWaterfall = %d (err=%v), want 2", len(wf), err)
	}

	// Step traces + hot files + tool cost leaderboard.
	if err := eng.RecordStepToolTrace(StepToolTrace{
		ThreadID: eng.SessionID, TurnID: "turn-1", Step: 1, ToolName: "read_file",
		RelPath: "internal/core/engine.go", OutputBytes: 12000, OutputTokensEst: 3000, IsReadOnly: true,
	}); err != nil {
		t.Fatalf("RecordStepToolTrace #1: %v", err)
	}
	if err := eng.RecordStepToolTrace(StepToolTrace{
		ThreadID: eng.SessionID, TurnID: "turn-1", Step: 2, ToolName: "read_file",
		RelPath: "internal/core/engine.go", OutputBytes: 120, OutputTokensEst: 30,
		SavedTokensEst: 2970, WasDedupSkip: true, IsReadOnly: true,
	}); err != nil {
		t.Fatalf("RecordStepToolTrace #2: %v", err)
	}

	tools, err := eng.TopToolStats(eng.SessionID, 5)
	if err != nil || len(tools) != 1 || tools[0].DedupSkips != 1 || tools[0].SavedTokensEst != 2970 {
		t.Fatalf("TopToolStats = %+v (err=%v)", tools, err)
	}
	hot, err := eng.TopHotFiles(eng.SessionID, 5)
	if err != nil || len(hot) != 1 || hot[0].InspectCalls != 2 {
		t.Fatalf("TopHotFiles = %+v (err=%v)", hot, err)
	}

	// Inspected file tracking + snapshot invalidation.
	if err := eng.UpsertInspectedFile(InspectedFileRecord{
		ThreadID: eng.SessionID, RelPath: "internal/core/engine.go", StartLine: 1, EndLine: 120,
		ContentSHA256: "abc123", LastTurnID: "turn-1", LastStep: 1, LastCondenseEpoch: 0,
	}); err != nil {
		t.Fatalf("UpsertInspectedFile: %v", err)
	}
	rec, ok, err := eng.GetInspectedFile(eng.SessionID, "internal/core/engine.go", 1, 120)
	if err != nil || !ok || rec.ContentSHA256 != "abc123" || rec.Invalidated {
		t.Fatalf("GetInspectedFile = %+v, ok=%v, err=%v", rec, ok, err)
	}
	if err := eng.UpsertTurnSnapshot(TurnSnapshotRecord{
		TurnID: "turn-1", ThreadID: eng.SessionID, RelPath: "internal/core/engine.go",
		State: "modified", PreHash: "abc123", PostHash: "def456", LinesAdded: 5, LinesRemoved: 2,
	}); err != nil {
		t.Fatalf("UpsertTurnSnapshot: %v", err)
	}
	recAfter, ok, err := eng.GetInspectedFile(eng.SessionID, "internal/core/engine.go", 1, 120)
	if err != nil || !ok || !recAfter.Invalidated {
		t.Fatalf("expected snapshot mutation to invalidate inspected file, got %+v (ok=%v err=%v)", recAfter, ok, err)
	}

	// Runtime state persistence.
	if err := eng.SaveTurnRuntimeState(TurnRuntimeState{
		ThreadID: eng.SessionID, CondenseEpoch: 2, LastPromptMode: "plan",
		PendingNotices: []string{"Pinned decision from /btw"}, ReadOnlySteps: 9,
	}); err != nil {
		t.Fatalf("SaveTurnRuntimeState: %v", err)
	}
	st, ok, err := eng.LoadTurnRuntimeState(eng.SessionID, "")
	if err != nil || !ok || st.CondenseEpoch != 2 || st.ReadOnlySteps != 9 || len(st.PendingNotices) != 1 {
		t.Fatalf("LoadTurnRuntimeState = %+v (ok=%v err=%v)", st, ok, err)
	}

	// Prune per-thread row ceiling.
	pruned, err := eng.PruneTelemetry(14, 1)
	if err != nil || pruned < 2 {
		t.Fatalf("PruneTelemetry(14, 1) = (%d, %v), want >=2 rows pruned", pruned, err)
	}

	// telemetry_mode=off becomes a clean no-op.
	if err := eng.SetProjectSetting("telemetry_mode", TelemetryModeOff); err != nil {
		t.Fatalf("set telemetry_mode=off: %v", err)
	}
	if err := eng.RecordTokenUsage(TokenUsageRecord{ThreadID: eng.SessionID, UsageID: "main", PromptTokens: 999}); err != nil {
		t.Fatalf("RecordTokenUsage when off: %v", err)
	}
	stats, err := eng.GetTelemetryDBStats()
	if err != nil || stats.TelemetryMode != TelemetryModeOff || stats.UsageLedgerRows != 1 {
		t.Fatalf("GetTelemetryDBStats = %+v (err=%v)", stats, err)
	}

	// Verify .gitignore includes .tether/telemetry.db*.
	gi, err := os.ReadFile(filepath.Join(eng.Workspace, ".gitignore"))
	if err != nil || !strings.Contains(string(gi), ".tether/telemetry.db*") {
		t.Fatalf(".gitignore missing .tether/telemetry.db*: %v\n%s", err, string(gi))
	}

	// Verify GetRecentContext fallback projects visible conversation_events when session_context is empty.
	_, _ = eng.AppendThreadEvent(ConversationEvent{
		ThreadID: eng.SessionID, Role: "user", Visibility: "visible", Channel: "chat",
		PayloadJSON: `{"role":"user","content":"hello hook fallback"}`,
	})
	recent, err := eng.GetRecentContext(10)
	if err != nil || len(recent) != 1 || recent[0].Content != "hello hook fallback" {
		t.Fatalf("GetRecentContext fallback = %+v (err=%v)", recent, err)
	}
}

func TestCrewLeasesAtomicDirectoryOverlapAndExpiry(t *testing.T) {
	eng := newTestEngine(t)
	if err := os.MkdirAll(filepath.Join(eng.Workspace, "internal", "harness"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(eng.Workspace, "internal", "harness", "runner.go"), []byte("package harness\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	m := eng.Mount()
	m.SetClockForTest(func() time.Time { return now })

	if err := m.AcquireLeaseLock("crew-dir", []string{"internal/harness"}, time.Minute); err != nil {
		t.Fatalf("AcquireLeaseLock dir: %v", err)
	}
	// Child file under leased directory must collide with ErrLeaseConflict even though rel_path strings differ.
	if err := m.AcquireLeaseLock("crew-file", []string{"internal/harness/runner.go"}, time.Minute); err == nil {
		t.Fatalf("expected ErrLeaseConflict for child file under leased directory")
	}

	// Expire crew-dir lease -> crew-file must acquire cleanly (stale PK row auto-cleaned).
	now = now.Add(2 * time.Minute)
	if err := m.AcquireLeaseLock("crew-file", []string{"internal/harness/runner.go"}, time.Minute); err != nil {
		t.Fatalf("expected crew-file lease after expiry, got: %v", err)
	}
	active, err := m.ListActiveLeases()
	if err != nil || len(active) != 1 || active[0].CrewID != "crew-file" {
		t.Fatalf("ListActiveLeases = %+v (err=%v), want crew-file only", active, err)
	}

	// CloseCrewSession removes crew_leases rows atomically.
	if err := eng.CloseCrewSession("crew-file", "closed", "done"); err != nil {
		t.Fatalf("CloseCrewSession: %v", err)
	}
	activeAfter, err := m.ListActiveLeases()
	if err != nil || len(activeAfter) != 0 {
		t.Fatalf("expected 0 active leases after CloseCrewSession, got %+v (err=%v)", activeAfter, err)
	}
}
