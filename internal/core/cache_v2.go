package core

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/crossparties/tether/internal/mount"
)

// RankedFileSummary describes a top-ranked repository file stored in cache.db.
type RankedFileSummary struct {
	RelPath      string  `json:"rel_path"`
	Lang         string  `json:"lang"`
	SizeBytes    int64   `json:"size_bytes"`
	IsTest       bool    `json:"is_test"`
	IsEntrypoint bool    `json:"is_entrypoint"`
	SymbolCount  int     `json:"symbol_count"`
	InDegree     int     `json:"in_degree"`
	RankScore    float64 `json:"rank_score"`
}

// CacheIndexStats summarizes .tether/cache.db inventory for Observatory & CLI/TUI `/inspect db`.
type CacheIndexStats struct {
	SchemaVersion  int                 `json:"schema_version"`
	WorkspaceFiles int                 `json:"workspace_files"`
	RepoFiles      int                 `json:"repo_files"`
	RepoSymbols    int                 `json:"repo_symbols"`
	RepoRefs       int                 `json:"repo_refs"`
	KBFiles        int                 `json:"kb_files"`
	KBChunks       int                 `json:"kb_chunks"`
	CacheDBBytes   int64               `json:"cache_db_bytes"`
	CacheWALBytes  int64               `json:"cache_wal_bytes"`
	RulesHash      string              `json:"rules_hash"`
	TopRankedFiles []RankedFileSummary `json:"top_ranked_files"`
}

// WorkspaceFileMeta represents a cached authorized file entry in cache.db.
type WorkspaceFileMeta struct {
	RelPath   string `json:"rel_path"`
	DirPath   string `json:"dir_path"`
	Ext       string `json:"ext"`
	Lang      string `json:"lang"`
	SizeBytes int64  `json:"size_bytes"`
	MtimeNs   int64  `json:"mtime_ns"`
	IsTest    bool   `json:"is_test"`
	IsDoc     bool   `json:"is_doc"`
}

func migrateCacheV2Schema(ctx context.Context, conn *sql.Conn, workspace string, currentVersion int) error {
	v2Schema := `
	CREATE TABLE IF NOT EXISTS cache_meta (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL DEFAULT '',
		updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);

	CREATE TABLE IF NOT EXISTS workspace_files (
		rel_path TEXT PRIMARY KEY,
		dir_path TEXT NOT NULL DEFAULT '',
		ext TEXT NOT NULL DEFAULT '',
		lang TEXT NOT NULL DEFAULT '',
		size_bytes INTEGER NOT NULL DEFAULT 0,
		mtime_ns INTEGER NOT NULL DEFAULT 0,
		content_sha256 TEXT NOT NULL DEFAULT '',
		is_test INTEGER NOT NULL DEFAULT 0,
		is_doc INTEGER NOT NULL DEFAULT 0,
		last_seen_gen INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX IF NOT EXISTS idx_workspace_files_dir ON workspace_files(dir_path);
	CREATE INDEX IF NOT EXISTS idx_workspace_files_ext ON workspace_files(ext);
	CREATE INDEX IF NOT EXISTS idx_workspace_files_gen ON workspace_files(last_seen_gen);

	CREATE TABLE IF NOT EXISTS repo_files (
		rel_path TEXT PRIMARY KEY,
		lang TEXT NOT NULL DEFAULT '',
		mtime_ns INTEGER NOT NULL DEFAULT 0,
		size_bytes INTEGER NOT NULL DEFAULT 0,
		is_test INTEGER NOT NULL DEFAULT 0,
		is_entrypoint INTEGER NOT NULL DEFAULT 0,
		symbol_count INTEGER NOT NULL DEFAULT 0,
		in_degree INTEGER NOT NULL DEFAULT 0,
		rank_score REAL NOT NULL DEFAULT 0
	);
	CREATE INDEX IF NOT EXISTS idx_repo_files_rank ON repo_files(is_test, rank_score DESC, rel_path ASC);

	CREATE TABLE IF NOT EXISTS repo_symbols (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		rel_path TEXT NOT NULL,
		name TEXT NOT NULL,
		kind TEXT NOT NULL,
		start_line INTEGER NOT NULL DEFAULT 0,
		end_line INTEGER NOT NULL DEFAULT 0,
		signature TEXT NOT NULL DEFAULT '',
		exported INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX IF NOT EXISTS idx_repo_symbols_path ON repo_symbols(rel_path, start_line);
	CREATE INDEX IF NOT EXISTS idx_repo_symbols_name ON repo_symbols(name, kind);

	CREATE VIRTUAL TABLE IF NOT EXISTS repo_symbols_fts USING fts5(
		name,
		signature,
		rel_path,
		kind,
		content='repo_symbols',
		content_rowid='id',
		tokenize='unicode61 tokenchars _'
	);

	CREATE TRIGGER IF NOT EXISTS repo_symbols_ai AFTER INSERT ON repo_symbols BEGIN
		INSERT INTO repo_symbols_fts(rowid, name, signature, rel_path, kind)
		VALUES (new.id, new.name, new.signature, new.rel_path, new.kind);
	END;

	CREATE TRIGGER IF NOT EXISTS repo_symbols_ad AFTER DELETE ON repo_symbols BEGIN
		INSERT INTO repo_symbols_fts(repo_symbols_fts, rowid, name, signature, rel_path, kind)
		VALUES ('delete', old.id, old.name, old.signature, old.rel_path, old.kind);
	END;

	CREATE TRIGGER IF NOT EXISTS repo_symbols_au AFTER UPDATE ON repo_symbols BEGIN
		INSERT INTO repo_symbols_fts(repo_symbols_fts, rowid, name, signature, rel_path, kind)
		VALUES ('delete', old.id, old.name, old.signature, old.rel_path, old.kind);
		INSERT INTO repo_symbols_fts(rowid, name, signature, rel_path, kind)
		VALUES (new.id, new.name, new.signature, new.rel_path, new.kind);
	END;

	CREATE TABLE IF NOT EXISTS repo_refs (
		from_path TEXT NOT NULL,
		ref_name TEXT NOT NULL,
		PRIMARY KEY (from_path, ref_name)
	);
	CREATE INDEX IF NOT EXISTS idx_repo_refs_name ON repo_refs(ref_name, from_path);
	`
	if _, err := conn.ExecContext(ctx, v2Schema); err != nil {
		return err
	}

	if currentVersion < 2 {
		if err := normalizeKBPathsInTx(ctx, conn, workspace); err != nil {
			return err
		}
		// Clear bloated legacy JSON payloads so RepoMap repopulates normalized repo_* tables cleanly.
		_, _ = conn.ExecContext(ctx, `DELETE FROM repomap_tags`)
	}
	return nil
}

// normalizeKBPathsInTx converts legacy absolute kb_documents.file_path rows to canonical relative POSIX paths.
func normalizeKBPathsInTx(ctx context.Context, conn *sql.Conn, workspace string) error {
	absRoot, _ := filepath.Abs(workspace)
	realRoot, rerr := mount.EvalSymlinksWithAncestor(absRoot)
	if rerr != nil {
		realRoot = absRoot
	}

	rows, err := conn.QueryContext(ctx, `SELECT DISTINCT file_path FROM kb_documents`)
	if err != nil {
		return err
	}
	var rawPaths []string
	for rows.Next() {
		var fp string
		if err := rows.Scan(&fp); err != nil {
			_ = rows.Close()
			return err
		}
		rawPaths = append(rawPaths, fp)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	for _, stored := range rawPaths {
		rel, outside := toCanonicalRelativePath(stored, absRoot, realRoot)
		if outside || rel == "" {
			if _, err := conn.ExecContext(ctx, `DELETE FROM kb_documents WHERE file_path = ?`, stored); err != nil {
				return err
			}
			continue
		}
		if rel == stored {
			continue
		}
		// If canonical rel already exists, drop the legacy duplicate; otherwise rewrite cleanly.
		var existing int
		_ = conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM kb_documents WHERE file_path = ?`, rel).Scan(&existing)
		if existing > 0 {
			if _, err := conn.ExecContext(ctx, `DELETE FROM kb_documents WHERE file_path = ?`, stored); err != nil {
				return err
			}
		} else {
			if _, err := conn.ExecContext(ctx, `UPDATE kb_documents SET file_path = ? WHERE file_path = ?`, rel, stored); err != nil {
				return err
			}
		}
	}
	return nil
}

func toCanonicalRelativePath(stored, absRoot, realRoot string) (string, bool) {
	trimmed := strings.TrimSpace(stored)
	if trimmed == "" {
		return "", true
	}
	if filepath.IsAbs(trimmed) {
		if r, err := filepath.Rel(absRoot, trimmed); err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(filepath.Clean(r)), false
		}
		if r, err := filepath.Rel(realRoot, trimmed); err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(filepath.Clean(r)), false
		}
		return "", true
	}
	rel := filepath.ToSlash(filepath.Clean(trimmed))
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", true
	}
	return rel, false
}

// ComputeMountRulesHash builds a fast deterministic fingerprint of all active mount and ignore rules
// so SearchKB can skip full-table ReconcileKB scans when ignore rules have not changed.
func (e *Engine) ComputeMountRulesHash() string {
	if e == nil {
		return ""
	}
	h := sha256.New()
	for _, p := range []string{
		filepath.Join(e.Workspace, ".tetherignore"),
		filepath.Join(e.Workspace, ".tether", "ignore"),
	} {
		data, err := os.ReadFile(p)
		if err == nil {
			_, _ = h.Write([]byte("FILE:" + filepath.Base(p) + ":"))
			_, _ = h.Write(data)
			_, _ = h.Write([]byte("\n"))
		} else {
			_, _ = h.Write([]byte("MISSING:" + filepath.Base(p) + "\n"))
		}
	}
	if e.readDB != nil {
		var ignoreLines []string
		if rows, err := e.readDB.Query(`SELECT pattern FROM mount_ignore_rules ORDER BY pattern ASC`); err == nil {
			for rows.Next() {
				var pat string
				if rows.Scan(&pat) == nil {
					ignoreLines = append(ignoreLines, pat)
				}
			}
			_ = rows.Close()
		}
		sort.Strings(ignoreLines)
		for _, pat := range ignoreLines {
			_, _ = h.Write([]byte("DBIGN:" + pat + "\n"))
		}
		var mountLines []string
		if rows, err := e.readDB.Query(`SELECT path, access_mode, status FROM mounted_files ORDER BY path ASC`); err == nil {
			for rows.Next() {
				var p, mode, st string
				if rows.Scan(&p, &mode, &st) == nil {
					mountLines = append(mountLines, p+"|"+mode+"|"+st)
				}
			}
			_ = rows.Close()
		}
		for _, ml := range mountLines {
			_, _ = h.Write([]byte("DBMNT:" + ml + "\n"))
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// GetCacheMeta reads a key from cache_meta in .tether/cache.db.
func (e *Engine) GetCacheMeta(key string) string {
	if e == nil || e.cacheDB == nil || strings.TrimSpace(key) == "" {
		return ""
	}
	var val string
	if err := e.cacheDB.QueryRow(`SELECT value FROM cache_meta WHERE key = ?`, strings.TrimSpace(key)).Scan(&val); err != nil {
		return ""
	}
	return val
}

// SetCacheMeta writes a key/value pair into cache_meta in .tether/cache.db.
func (e *Engine) SetCacheMeta(key, value string) error {
	if e == nil || e.cacheDB == nil {
		return fmt.Errorf("cache db is closed")
	}
	_, err := e.cacheDB.Exec(`
		INSERT INTO cache_meta (key, value, updated_at)
		VALUES (?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(key) DO UPDATE SET
			value = excluded.value,
			updated_at = CURRENT_TIMESTAMP
	`, strings.TrimSpace(key), value)
	return err
}

// CacheIndexStats inspects .tether/cache.db counts, disk sizes, and top ranked production files
// while strictly filtering returned file paths through AuthorizePath (5-point security).
func (e *Engine) CacheIndexStats() (CacheIndexStats, error) {
	stats := CacheIndexStats{
		SchemaVersion: CacheSchemaVersion,
	}
	if e == nil || e.cacheDB == nil {
		return stats, nil
	}
	_ = e.cacheDB.QueryRow(`PRAGMA user_version;`).Scan(&stats.SchemaVersion)
	_ = e.cacheDB.QueryRow(`SELECT COUNT(*) FROM workspace_files`).Scan(&stats.WorkspaceFiles)
	_ = e.cacheDB.QueryRow(`SELECT COUNT(*) FROM repo_files`).Scan(&stats.RepoFiles)
	_ = e.cacheDB.QueryRow(`SELECT COUNT(*) FROM repo_symbols`).Scan(&stats.RepoSymbols)
	_ = e.cacheDB.QueryRow(`SELECT COUNT(*) FROM repo_refs`).Scan(&stats.RepoRefs)
	_ = e.cacheDB.QueryRow(`SELECT COUNT(DISTINCT file_path), COUNT(*) FROM kb_documents`).Scan(&stats.KBFiles, &stats.KBChunks)
	stats.RulesHash = e.GetCacheMeta("kb_rules_hash")

	cachePath := filepath.Join(e.Workspace, ".tether", "cache.db")
	stats.CacheDBBytes = fileSizeOrZero(cachePath)
	stats.CacheWALBytes = fileSizeOrZero(cachePath + "-wal")

	mountEng := e.Mount()
	rows, err := e.cacheDB.Query(`
		SELECT rel_path, lang, size_bytes, is_test, is_entrypoint, symbol_count, in_degree, rank_score
		FROM repo_files
		ORDER BY is_test ASC, rank_score DESC, rel_path ASC
		LIMIT 25
	`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var r RankedFileSummary
			var isTest, isEntry int
			if err := rows.Scan(&r.RelPath, &r.Lang, &r.SizeBytes, &isTest, &isEntry, &r.SymbolCount, &r.InDegree, &r.RankScore); err != nil {
				continue
			}
			if !mountEng.AuthorizePath(r.RelPath, mount.OpRead, "code").Allowed {
				continue
			}
			r.IsTest = isTest != 0
			r.IsEntrypoint = isEntry != 0
			stats.TopRankedFiles = append(stats.TopRankedFiles, r)
			if len(stats.TopRankedFiles) >= 10 {
				break
			}
		}
	}
	return stats, nil
}

func fileSizeOrZero(path string) int64 {
	if fi, err := os.Stat(path); err == nil {
		return fi.Size()
	}
	return 0
}
