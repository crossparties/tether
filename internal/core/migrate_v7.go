package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
)

// MemoryHit is one topical search match returned from memory_fts (decisions or learned_patterns).
type MemoryHit struct {
	Kind  string  `json:"kind"` // "decision" | "pattern"
	RefID int64   `json:"ref_id"`
	Scope string  `json:"scope"`
	Title string  `json:"title"`
	Body  string  `json:"body"`
	Score float64 `json:"score"`
}

func backfillV7Schema(ctx context.Context, conn *sql.Conn) error {
	// 1. Backfill conversation_threads.session_id from matching sessions.id or latest active session.
	if _, err := conn.ExecContext(ctx, `
		UPDATE conversation_threads
		SET session_id = id
		WHERE session_id = '' AND id IN (SELECT id FROM sessions)
	`); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `
		UPDATE conversation_threads
		SET session_id = COALESCE((SELECT id FROM sessions WHERE status = 'active' ORDER BY updated_at DESC LIMIT 1), '')
		WHERE session_id = ''
	`); err != nil {
		return err
	}

	// 2. Backfill conversation_events visibility & channel safely (handles both valid JSON and legacy/compressed rows).
	if _, err := conn.ExecContext(ctx, `
		UPDATE conversation_events
		SET visibility = CASE
				WHEN json_valid(payload_json) AND json_extract(payload_json, '$.visibility') IN ('visible', 'process', 'internal')
					THEN json_extract(payload_json, '$.visibility')
				WHEN role = 'user' THEN 'visible'
				WHEN role = 'assistant' AND (
					NOT json_valid(payload_json)
					OR COALESCE(trim(CAST(json_extract(payload_json, '$.content') AS TEXT)), '') <> ''
					OR COALESCE(trim(CAST(json_extract(payload_json, '$.reasoning_content') AS TEXT)), '') <> ''
				) THEN 'visible'
				ELSE 'process'
			END,
			channel = CASE
				WHEN json_valid(payload_json) AND json_extract(payload_json, '$.channel') IN ('chat', 'background')
					THEN json_extract(payload_json, '$.channel')
				WHEN role = 'user' THEN 'chat'
				WHEN role = 'assistant' AND (
					NOT json_valid(payload_json)
					OR COALESCE(trim(CAST(json_extract(payload_json, '$.content') AS TEXT)), '') <> ''
					OR COALESCE(trim(CAST(json_extract(payload_json, '$.reasoning_content') AS TEXT)), '') <> ''
				) THEN 'chat'
				ELSE 'background'
			END
	`); err != nil {
		return err
	}

	// 3. Backfill crew_leases from active crew_sessions.lease_files_json.
	rows, err := conn.QueryContext(ctx, `
		SELECT id, parent_thread_id, lease_files_json, lease_expires_at
		FROM crew_sessions
		WHERE status = 'active' AND lease_files_json <> '[]' AND lease_files_json <> ''
	`)
	if err == nil {
		type leaseRow struct {
			id, parent, raw string
			exp             sql.NullString
		}
		var active []leaseRow
		for rows.Next() {
			var lr leaseRow
			if sErr := rows.Scan(&lr.id, &lr.parent, &lr.raw, &lr.exp); sErr == nil {
				active = append(active, lr)
			}
		}
		_ = rows.Close()
		for _, lr := range active {
			var files []string
			if json.Unmarshal([]byte(lr.raw), &files) != nil {
				continue
			}
			for _, f := range files {
				clean := filepath.ToSlash(filepath.Clean(strings.TrimSpace(f)))
				if clean == "" || clean == "." {
					continue
				}
				var expVal any
				if lr.exp.Valid && strings.TrimSpace(lr.exp.String) != "" {
					expVal = lr.exp.String
				}
				_, _ = conn.ExecContext(ctx, `
					INSERT OR IGNORE INTO crew_leases (rel_path, crew_id, parent_thread_id, expires_at)
					VALUES (?, ?, ?, ?)
				`, clean, lr.id, lr.parent, expVal)
			}
		}
	}

	// 4. Rebuild memory_fts idempotently from existing decisions & learned_patterns.
	if _, err := conn.ExecContext(ctx, `DELETE FROM memory_fts`); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO memory_fts (kind, ref_id, scope, title, body)
		SELECT 'decision', id, COALESCE(git_branch, 'default'), COALESCE(topic, ''),
		       COALESCE(decision, '') || CASE WHEN COALESCE(reason, '') <> '' THEN ' (reason: ' || reason || ')' ELSE '' END
		FROM decisions
	`); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO memory_fts (kind, ref_id, scope, title, body)
		SELECT 'pattern', id, COALESCE(rel_path, ''), COALESCE(pattern_type, ''), COALESCE(description, '')
		FROM learned_patterns
	`); err != nil {
		return err
	}
	return nil
}

func extractDisplayTextFromEventPayload(raw string) string {
	var p map[string]any
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return strings.TrimSpace(raw)
	}
	if dc, ok := p["display_content"].(string); ok && strings.TrimSpace(dc) != "" {
		return strings.TrimSpace(dc)
	}
	if c, ok := p["content"].(string); ok && strings.TrimSpace(c) != "" {
		return strings.TrimSpace(c)
	}
	return ""
}

// SearchMemory searches persisted decisions and learned_patterns via SQLite FTS5.
func (e *Engine) SearchMemory(query string, limit int) ([]MemoryHit, error) {
	if e == nil || e.readDB == nil {
		return nil, nil
	}
	q := sanitizeMemoryFTSQuery(query)
	if q == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 5
	}
	rows, err := e.readDB.Query(`
		SELECT kind, ref_id, scope, title, body, rank
		FROM memory_fts
		WHERE memory_fts MATCH ?
		ORDER BY rank
		LIMIT ?
	`, q, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var hits []MemoryHit
	for rows.Next() {
		var h MemoryHit
		if err := rows.Scan(&h.Kind, &h.RefID, &h.Scope, &h.Title, &h.Body, &h.Score); err != nil {
			return nil, err
		}
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

func sanitizeMemoryFTSQuery(raw string) string {
	fields := strings.Fields(raw)
	var terms []string
	for _, f := range fields {
		var clean strings.Builder
		for _, r := range f {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
				clean.WriteRune(r)
			}
		}
		tok := clean.String()
		if len(tok) >= 2 {
			terms = append(terms, `"`+tok+`"`)
		}
		if len(terms) >= 8 {
			break
		}
	}
	return strings.Join(terms, " OR ")
}
