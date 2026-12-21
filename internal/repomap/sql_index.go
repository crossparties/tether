package repomap

import (
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/crossparties/tether/internal/mount"
)

// SymbolMatch describes a single symbol returned by LookupSymbols (`code_lookup`).
type SymbolMatch struct {
	RelPath   string `json:"rel_path"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line,omitempty"`
	Signature string `json:"signature"`
}

type repoFileMeta struct {
	RelPath      string
	Lang         string
	MtimeNs      int64
	SizeBytes    int64
	IsTest       bool
	IsEntrypoint bool
	SymbolCount  int
	InDegree     int
	RankScore    float64
}

type wsFileScan struct {
	RelPath   string
	DirPath   string
	Ext       string
	Lang      string
	SizeBytes int64
	MtimeNs   int64
	IsTest    bool
	IsDoc     bool
}

func (b *Builder) ensureNormalizedTables() error {
	if b.cacheDB == nil {
		return nil
	}
	ddl := `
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

	CREATE TABLE IF NOT EXISTS repomap_tags (
		file_path TEXT PRIMARY KEY,
		mtime_ns INTEGER NOT NULL DEFAULT 0,
		lang TEXT NOT NULL DEFAULT '',
		tags_json TEXT NOT NULL DEFAULT '[]'
	);
	`
	_, err := b.cacheDB.Exec(ddl)
	return err
}

func isDocExt(ext string) bool {
	switch strings.ToLower(strings.TrimPrefix(ext, ".")) {
	case "md", "mdx", "markdown", "rst", "txt":
		return true
	}
	return false
}

func isExportedSymbol(lang, name, sig string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	switch lang {
	case "go":
		r := []rune(name)[0]
		return unicode.IsUpper(r)
	case "rust":
		return strings.HasPrefix(strings.TrimSpace(sig), "pub ")
	case "ts", "js", "svelte":
		return strings.HasPrefix(strings.TrimSpace(sig), "export ")
	case "python":
		return !strings.HasPrefix(name, "_")
	default:
		return true
	}
}

// refreshNormalized scans authorized workspace files, updates workspace_files & normalized
// repo_files / repo_symbols / repo_refs tables incrementally (mtime_ns + size_bytes), and
// recomputes production-prioritized rank_score directly in SQLite.
func (b *Builder) refreshNormalized() (RefreshStats, error) {
	var stats RefreshStats
	if err := b.ensureNormalizedTables(); err != nil {
		return stats, err
	}

	existing := make(map[string]repoFileMeta)
	rows, err := b.cacheDB.Query(`SELECT rel_path, lang, mtime_ns, size_bytes FROM repo_files`)
	if err != nil {
		return stats, err
	}
	for rows.Next() {
		var m repoFileMeta
		if err := rows.Scan(&m.RelPath, &m.Lang, &m.MtimeNs, &m.SizeBytes); err != nil {
			_ = rows.Close()
			return stats, err
		}
		existing[m.RelPath] = m
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return stats, err
	}
	_ = rows.Close()

	type codeTarget struct {
		relPath   string
		absPath   string
		lang      string
		mtimeNs   int64
		sizeBytes int64
	}
	var codeTargets []codeTarget
	var allFiles []wsFileScan

	walkErr := filepath.WalkDir(b.workspace, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if path == b.workspace {
				return nil
			}
			name := d.Name()
			if name == ".git" || name == ".tether" || strings.HasPrefix(name, ".") || mount.IsDefaultSkipDirName(name) {
				return filepath.SkipDir
			}
			if relDir, err := filepath.Rel(b.workspace, path); err == nil {
				if b.mountEngine.ShouldSkipDir(filepath.ToSlash(relDir)) {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(b.workspace, path)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		dec := b.mountEngine.AuthorizePath(relSlash, mount.OpRead, "code")
		if !dec.Allowed || dec.IsDir {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(relSlash)), ".")
		lang := detectLanguage(relSlash)
		dirPath := filepath.ToSlash(filepath.Dir(relSlash))
		if dirPath == "." {
			dirPath = ""
		}
		allFiles = append(allFiles, wsFileScan{
			RelPath:   relSlash,
			DirPath:   dirPath,
			Ext:       ext,
			Lang:      lang,
			SizeBytes: info.Size(),
			MtimeNs:   info.ModTime().UnixNano(),
			IsTest:    isTestFile(relSlash),
			IsDoc:     isDocExt(ext),
		})
		if lang == "" || info.Size() > maxRepoMapFileSize {
			return nil
		}
		if !b.mountEngine.ShouldIndexRepoMap(relSlash) {
			return nil
		}
		codeTargets = append(codeTargets, codeTarget{
			relPath:   relSlash,
			absPath:   path,
			lang:      lang,
			mtimeNs:   info.ModTime().UnixNano(),
			sizeBytes: info.Size(),
		})
		return nil
	})
	if walkErr != nil {
		return stats, walkErr
	}

	sort.Slice(codeTargets, func(i, j int) bool {
		return codeTargets[i].relPath < codeTargets[j].relPath
	})

	activeCode := make(map[string]bool, len(codeTargets))
	type parsedUpsert struct {
		cf        cachedFile
		sizeBytes int64
	}
	var toUpsert []parsedUpsert

	for _, t := range codeTargets {
		activeCode[t.relPath] = true
		stats.TotalFiles++

		if prev, ok := existing[t.relPath]; ok && prev.MtimeNs == t.mtimeNs && prev.SizeBytes == t.sizeBytes && prev.MtimeNs != 0 && prev.Lang == t.lang {
			stats.CacheHits++
			continue
		}

		src, err := os.ReadFile(t.absPath)
		if err != nil {
			continue
		}
		tags, refs := extractTags(t.relPath, t.lang, src)
		stats.ParsedFiles++
		toUpsert = append(toUpsert, parsedUpsert{
			cf: cachedFile{
				RelPath: t.relPath,
				MtimeNs: t.mtimeNs,
				Lang:    t.lang,
				Tags:    tags,
				Refs:    refs,
			},
			sizeBytes: t.sizeBytes,
		})
	}

	var toPurge []string
	for fp := range existing {
		if !activeCode[fp] {
			toPurge = append(toPurge, fp)
		}
	}
	sort.Strings(toPurge)
	stats.PurgedFiles = len(toPurge)

	if len(toUpsert) == 0 && len(toPurge) == 0 {
		// Fast check if workspace_files is empty on first run after schema migration.
		var wsCount int
		_ = b.cacheDB.QueryRow(`SELECT COUNT(*) FROM workspace_files`).Scan(&wsCount)
		if wsCount == len(allFiles) {
			return stats, nil
		}
	}

	tx, err := b.cacheDB.Begin()
	if err != nil {
		return stats, err
	}
	defer tx.Rollback()

	// Sync workspace_files snapshot cleanly.
	if err := syncWorkspaceFilesInTx(tx, allFiles); err != nil {
		return stats, err
	}

	if len(toPurge) > 0 {
		delFile, err := tx.Prepare(`DELETE FROM repo_files WHERE rel_path = ?`)
		if err != nil {
			return stats, err
		}
		delSym, err := tx.Prepare(`DELETE FROM repo_symbols WHERE rel_path = ?`)
		if err != nil {
			_ = delFile.Close()
			return stats, err
		}
		delRef, err := tx.Prepare(`DELETE FROM repo_refs WHERE from_path = ?`)
		if err != nil {
			_ = delFile.Close()
			_ = delSym.Close()
			return stats, err
		}
		delLegacy, _ := tx.Prepare(`DELETE FROM repomap_tags WHERE file_path = ?`)
		for _, fp := range toPurge {
			_, _ = delFile.Exec(fp)
			_, _ = delSym.Exec(fp)
			_, _ = delRef.Exec(fp)
			if delLegacy != nil {
				_, _ = delLegacy.Exec(fp)
			}
		}
		_ = delFile.Close()
		_ = delSym.Close()
		_ = delRef.Close()
		if delLegacy != nil {
			_ = delLegacy.Close()
		}
	}

	if len(toUpsert) > 0 {
		insFile, err := tx.Prepare(`
			INSERT INTO repo_files (rel_path, lang, mtime_ns, size_bytes, is_test, is_entrypoint, symbol_count)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(rel_path) DO UPDATE SET
				lang = excluded.lang,
				mtime_ns = excluded.mtime_ns,
				size_bytes = excluded.size_bytes,
				is_test = excluded.is_test,
				is_entrypoint = excluded.is_entrypoint,
				symbol_count = excluded.symbol_count
		`)
		if err != nil {
			return stats, err
		}
		delSym, err := tx.Prepare(`DELETE FROM repo_symbols WHERE rel_path = ?`)
		if err != nil {
			_ = insFile.Close()
			return stats, err
		}
		insSym, err := tx.Prepare(`
			INSERT INTO repo_symbols (rel_path, name, kind, start_line, end_line, signature, exported)
			VALUES (?, ?, ?, ?, 0, ?, ?)
		`)
		if err != nil {
			_ = insFile.Close()
			_ = delSym.Close()
			return stats, err
		}
		delRef, err := tx.Prepare(`DELETE FROM repo_refs WHERE from_path = ?`)
		if err != nil {
			_ = insFile.Close()
			_ = delSym.Close()
			_ = insSym.Close()
			return stats, err
		}
		insRef, err := tx.Prepare(`INSERT OR IGNORE INTO repo_refs (from_path, ref_name) VALUES (?, ?)`)
		if err != nil {
			_ = insFile.Close()
			_ = delSym.Close()
			_ = insSym.Close()
			_ = delRef.Close()
			return stats, err
		}

		for _, u := range toUpsert {
			cf := u.cf
			isT := 0
			if isTestFile(cf.RelPath) {
				isT = 1
			}
			isE := 0
			if isEntrypointFile(cf.RelPath) {
				isE = 1
			}
			if _, err := insFile.Exec(cf.RelPath, cf.Lang, cf.MtimeNs, u.sizeBytes, isT, isE, len(cf.Tags)); err != nil {
				_ = insFile.Close()
				_ = delSym.Close()
				_ = insSym.Close()
				_ = delRef.Close()
				_ = insRef.Close()
				return stats, err
			}
			if _, err := delSym.Exec(cf.RelPath); err != nil {
				_ = insFile.Close()
				_ = delSym.Close()
				_ = insSym.Close()
				_ = delRef.Close()
				_ = insRef.Close()
				return stats, err
			}
			for _, tag := range cf.Tags {
				exp := 0
				if isExportedSymbol(cf.Lang, tag.Name, tag.Signature) {
					exp = 1
				}
				if _, err := insSym.Exec(cf.RelPath, tag.Name, tag.Kind, tag.Line, tag.Signature, exp); err != nil {
					_ = insFile.Close()
					_ = delSym.Close()
					_ = insSym.Close()
					_ = delRef.Close()
					_ = insRef.Close()
					return stats, err
				}
			}
			if _, err := delRef.Exec(cf.RelPath); err != nil {
				_ = insFile.Close()
				_ = delSym.Close()
				_ = insSym.Close()
				_ = delRef.Close()
				_ = insRef.Close()
				return stats, err
			}
			for _, ref := range cf.Refs {
				if strings.TrimSpace(ref) == "" {
					continue
				}
				if _, err := insRef.Exec(cf.RelPath, ref); err != nil {
					_ = insFile.Close()
					_ = delSym.Close()
					_ = insSym.Close()
					_ = delRef.Close()
					_ = insRef.Close()
					return stats, err
				}
			}
		}

		_ = insFile.Close()
		_ = delSym.Close()
		_ = insSym.Close()
		_ = delRef.Close()
		_ = insRef.Close()
	}

	if len(toUpsert) > 0 || len(toPurge) > 0 {
		if err := recomputeRepoRanksInTx(tx); err != nil {
			return stats, err
		}
	}

	return stats, tx.Commit()
}

func syncWorkspaceFilesInTx(tx *sql.Tx, files []wsFileScan) error {
	var gen int64
	_ = tx.QueryRow(`SELECT COALESCE(MAX(last_seen_gen), 0) + 1 FROM workspace_files`).Scan(&gen)
	if gen <= 0 {
		gen = 1
	}

	stmt, err := tx.Prepare(`
		INSERT INTO workspace_files (rel_path, dir_path, ext, lang, size_bytes, mtime_ns, is_test, is_doc, last_seen_gen)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(rel_path) DO UPDATE SET
			dir_path = excluded.dir_path,
			ext = excluded.ext,
			lang = excluded.lang,
			size_bytes = excluded.size_bytes,
			mtime_ns = excluded.mtime_ns,
			is_test = excluded.is_test,
			is_doc = excluded.is_doc,
			last_seen_gen = excluded.last_seen_gen
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, f := range files {
		isT := 0
		if f.IsTest {
			isT = 1
		}
		isD := 0
		if f.IsDoc {
			isD = 1
		}
		if _, err := stmt.Exec(f.RelPath, f.DirPath, f.Ext, f.Lang, f.SizeBytes, f.MtimeNs, isT, isD, gen); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`DELETE FROM workspace_files WHERE last_seen_gen < ?`, gen)
	return err
}

// recomputeRepoRanksInTx computes in_degree & rank_score directly in SQLite:
//   - Ignores noisy/ubiquitous symbol names (len <= 3 or defined in > 5 files like Error/Close/String).
//   - Counts cross-file references primarily from non-test files.
//   - Strongly favors production code (is_test = 0) and entrypoints over test fixtures/mocks.
func recomputeRepoRanksInTx(tx *sql.Tx) error {
	_, err := tx.Exec(`
		WITH distinct_defs AS (
			SELECT name
			FROM repo_symbols
			WHERE LENGTH(name) > 3
			GROUP BY name
			HAVING COUNT(DISTINCT rel_path) <= 5
		),
		in_deg AS (
			SELECT s.rel_path AS target_path,
			       COUNT(DISTINCT CASE WHEN COALESCE(rf.is_test, 0) = 0 THEN r.from_path END) AS prod_refs,
			       COUNT(DISTINCT r.from_path) AS all_refs
			FROM repo_symbols s
			JOIN distinct_defs dd ON dd.name = s.name
			JOIN repo_refs r ON r.ref_name = s.name AND r.from_path != s.rel_path
			LEFT JOIN repo_files rf ON rf.rel_path = r.from_path
			GROUP BY s.rel_path
		)
		UPDATE repo_files
		SET
			in_degree = COALESCE((SELECT all_refs FROM in_deg WHERE target_path = repo_files.rel_path), 0),
			rank_score = (
				CASE WHEN is_test = 0 THEN 100.0 ELSE -500.0 END
				+ CASE WHEN is_entrypoint = 1 AND is_test = 0 THEN 40.0 ELSE 0.0 END
				+ COALESCE((SELECT prod_refs FROM in_deg WHERE target_path = repo_files.rel_path), 0) * 20.0
				+ COALESCE((SELECT all_refs - prod_refs FROM in_deg WHERE target_path = repo_files.rel_path), 0) * 4.0
				+ MIN(symbol_count, 40) * 1.5
			)
	`)
	return err
}

func (b *Builder) ensureSingleFileFresh(relPath, canonicalPath string) error {
	if b.cacheDB == nil {
		return nil
	}
	if err := b.ensureNormalizedTables(); err != nil {
		return err
	}
	lang := detectLanguage(relPath)
	if lang == "" {
		return nil
	}
	info, err := os.Stat(canonicalPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxRepoMapFileSize {
		return nil
	}
	mtimeNs := info.ModTime().UnixNano()
	var cachedMtime, cachedSize int64
	var cachedLang string
	err = b.cacheDB.QueryRow(`SELECT mtime_ns, size_bytes, lang FROM repo_files WHERE rel_path = ?`, relPath).Scan(&cachedMtime, &cachedSize, &cachedLang)
	if err == nil && cachedMtime == mtimeNs && cachedSize == info.Size() && cachedLang == lang && cachedMtime != 0 {
		return nil
	}
	src, err := os.ReadFile(canonicalPath)
	if err != nil {
		return err
	}
	tags, refs := extractTags(relPath, lang, src)

	tx, err := b.cacheDB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	isT := 0
	if isTestFile(relPath) {
		isT = 1
	}
	isE := 0
	if isEntrypointFile(relPath) {
		isE = 1
	}
	if _, err := tx.Exec(`
		INSERT INTO repo_files (rel_path, lang, mtime_ns, size_bytes, is_test, is_entrypoint, symbol_count)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(rel_path) DO UPDATE SET
			lang = excluded.lang,
			mtime_ns = excluded.mtime_ns,
			size_bytes = excluded.size_bytes,
			is_test = excluded.is_test,
			is_entrypoint = excluded.is_entrypoint,
			symbol_count = excluded.symbol_count
	`, relPath, lang, mtimeNs, info.Size(), isT, isE, len(tags)); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM repo_symbols WHERE rel_path = ?`, relPath); err != nil {
		return err
	}
	for _, tag := range tags {
		exp := 0
		if isExportedSymbol(lang, tag.Name, tag.Signature) {
			exp = 1
		}
		if _, err := tx.Exec(`INSERT INTO repo_symbols (rel_path, name, kind, start_line, end_line, signature, exported) VALUES (?, ?, ?, ?, 0, ?, ?)`,
			relPath, tag.Name, tag.Kind, tag.Line, tag.Signature, exp); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM repo_refs WHERE from_path = ?`, relPath); err != nil {
		return err
	}
	for _, ref := range refs {
		if strings.TrimSpace(ref) != "" {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO repo_refs (from_path, ref_name) VALUES (?, ?)`, relPath, ref); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (b *Builder) loadTagsForFileSQL(relPath string) ([]Tag, error) {
	rows, err := b.cacheDB.Query(`
		SELECT name, kind, start_line, signature
		FROM repo_symbols
		WHERE rel_path = ?
		ORDER BY start_line ASC, id ASC
	`, relPath)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tags []Tag
	for rows.Next() {
		var t Tag
		if err := rows.Scan(&t.Name, &t.Kind, &t.Line, &t.Signature); err != nil {
			return nil, err
		}
		tags = append(tags, t)
	}
	return tags, rows.Err()
}

func (b *Builder) buildBaselineSQL(tokenBudget int) (string, map[string]bool) {
	if _, err := b.refreshNormalized(); err != nil {
		return "", nil
	}

	rows, err := b.cacheDB.Query(`
		SELECT rel_path, lang
		FROM repo_files
		WHERE symbol_count > 0
		ORDER BY is_test ASC, rank_score DESC, rel_path ASC
		LIMIT 120
	`)
	if err != nil {
		return "", nil
	}
	type candidate struct {
		relPath string
		lang    string
	}
	var cands []candidate
	for rows.Next() {
		var c candidate
		if rows.Scan(&c.relPath, &c.lang) == nil {
			cands = append(cands, c)
		}
	}
	_ = rows.Close()

	if len(cands) == 0 {
		return "", nil
	}

	covered := make(map[string]bool)
	var out strings.Builder
	header := "# RepoMap (Baseline)\n"
	out.WriteString(header)
	usedTokens := EstimateTokens(header)

	for _, c := range cands {
		if !b.mountEngine.AuthorizePath(c.relPath, mount.OpRead, "code").Allowed {
			continue
		}
		tags, err := b.loadTagsForFileSQL(c.relPath)
		if err != nil || len(tags) == 0 {
			continue
		}
		cf := cachedFile{RelPath: c.relPath, Lang: c.lang, Tags: tags}
		block := formatFileTags(cf, tokenBudget-usedTokens)
		if block == "" {
			continue
		}
		bt := EstimateTokens(block)
		if usedTokens+bt > tokenBudget && len(covered) > 0 {
			break
		}
		out.WriteString(block)
		usedTokens += bt
		covered[c.relPath] = true
		if usedTokens >= tokenBudget {
			break
		}
	}

	if len(covered) == 0 {
		return "", nil
	}
	return strings.TrimRight(out.String(), "\n"), covered
}

func (b *Builder) buildDeltaSQL(focusFiles []string, excludeBaseline map[string]bool, tokenBudget int) string {
	if err := b.ensureNormalizedTables(); err != nil {
		return ""
	}
	var focusList []string
	focusSet := make(map[string]bool)
	for _, raw := range focusFiles {
		trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
		if trimmed == "" {
			continue
		}
		dec := b.mountEngine.AuthorizePath(trimmed, mount.OpRead, "code")
		if !dec.Allowed || dec.IsDir {
			continue
		}
		if focusSet[dec.RelPath] {
			continue
		}
		_ = b.ensureSingleFileFresh(dec.RelPath, dec.CanonicalPath)
		focusSet[dec.RelPath] = true
		focusList = append(focusList, dec.RelPath)
	}
	if len(focusList) == 0 {
		return ""
	}
	sort.Strings(focusList)

	type scoredPath struct {
		relPath string
		score   int
	}
	scored := make([]scoredPath, 0, len(focusList)+16)
	seen := make(map[string]bool)

	for _, fp := range focusList {
		if excludeBaseline != nil && excludeBaseline[fp] {
			continue
		}
		seen[fp] = true
		scored = append(scored, scoredPath{relPath: fp, score: 1000})
	}

	// Query 1-hop symbol neighbors directly from normalized SQLite tables (O(ms), zero JSON decode).
	placeholders := strings.Repeat("?,", len(focusList))
	placeholders = strings.TrimSuffix(placeholders, ",")
	args := make([]any, 0, len(focusList))
	for _, fp := range focusList {
		args = append(args, fp)
	}
	query := fmt.Sprintf(`
		WITH rare_defs AS (
			SELECT name FROM repo_symbols
			WHERE LENGTH(name) > 3
			GROUP BY name
			HAVING COUNT(DISTINCT rel_path) <= 8
		)
		SELECT s.rel_path, COUNT(DISTINCT r.ref_name) AS shared
		FROM repo_refs r
		JOIN rare_defs rd ON rd.name = r.ref_name
		JOIN repo_symbols s ON s.name = r.ref_name
		JOIN repo_files rf ON rf.rel_path = s.rel_path
		WHERE r.from_path IN (%s)
		  AND s.rel_path != r.from_path
		GROUP BY s.rel_path
		ORDER BY rf.is_test ASC, shared DESC, s.rel_path ASC
		LIMIT 20
	`, placeholders)
	if rows, err := b.cacheDB.Query(query, args...); err == nil {
		for rows.Next() {
			var rel string
			var shared int
			if rows.Scan(&rel, &shared) == nil {
				if seen[rel] || focusSet[rel] || (excludeBaseline != nil && excludeBaseline[rel]) {
					continue
				}
				if !b.mountEngine.AuthorizePath(rel, mount.OpRead, "code").Allowed {
					continue
				}
				seen[rel] = true
				scored = append(scored, scoredPath{relPath: rel, score: shared * 2})
			}
		}
		_ = rows.Close()
	}

	if len(scored) == 0 {
		return ""
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].relPath < scored[j].relPath
	})

	var out strings.Builder
	header := "# RepoMap (Focused Delta)\n"
	out.WriteString(header)
	usedTokens := EstimateTokens(header)
	included := 0

	for _, sp := range scored {
		tags, err := b.loadTagsForFileSQL(sp.relPath)
		if err != nil || len(tags) == 0 {
			continue
		}
		block := formatFileTags(cachedFile{RelPath: sp.relPath, Tags: tags}, tokenBudget-usedTokens)
		if block == "" {
			continue
		}
		bt := EstimateTokens(block)
		if usedTokens+bt > tokenBudget && included > 0 {
			break
		}
		out.WriteString(block)
		usedTokens += bt
		included++
		if usedTokens >= tokenBudget {
			break
		}
	}
	if included == 0 {
		return ""
	}
	return strings.TrimRight(out.String(), "\n")
}

// LookupSymbols searches indexed code symbols using cache.db FTS5 (`repo_symbols_fts`)
// and strictly enforces AuthorizePath (5-point security) on every returned hit.
func (b *Builder) LookupSymbols(query, pathPrefix, kind string, limit int) ([]SymbolMatch, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, fmt.Errorf("query is required")
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	kind = strings.ToLower(strings.TrimSpace(kind))
	pathPrefix = strings.TrimPrefix(filepath.ToSlash(filepath.Clean(strings.TrimSpace(pathPrefix))), "./")
	if pathPrefix == "." {
		pathPrefix = ""
	}
	if strings.Contains(pathPrefix, "..") || strings.HasPrefix(pathPrefix, "/") {
		return nil, fmt.Errorf("access denied: invalid path prefix %q", pathPrefix)
	}
	if pathPrefix != "" {
		dec := b.mountEngine.AuthorizePath(pathPrefix, mount.OpRead, "code")
		if !dec.Allowed {
			return nil, fmt.Errorf("%s", dec.Reason)
		}
		pathPrefix = dec.RelPath
	}

	if b.cacheDB == nil {
		return b.lookupSymbolsFallback(q, pathPrefix, kind, limit)
	}
	if err := b.ensureNormalizedTables(); err != nil {
		return nil, err
	}

	// Lazily build index if repo_files is currently empty.
	var indexedCount int
	_ = b.cacheDB.QueryRow(`SELECT COUNT(*) FROM repo_files`).Scan(&indexedCount)
	if indexedCount == 0 {
		if _, err := b.refreshNormalized(); err != nil {
			return nil, err
		}
	}

	ftsExpr := buildFTSQueryExpr(q)
	seenKey := make(map[string]bool)
	var out []SymbolMatch

	appendRows := func(rows *sql.Rows) error {
		defer rows.Close()
		for rows.Next() {
			var m SymbolMatch
			if err := rows.Scan(&m.RelPath, &m.Name, &m.Kind, &m.StartLine, &m.EndLine, &m.Signature); err != nil {
				return err
			}
			if kind != "" && strings.ToLower(m.Kind) != kind {
				continue
			}
			if pathPrefix != "" && m.RelPath != pathPrefix && !strings.HasPrefix(m.RelPath, pathPrefix+"/") {
				continue
			}
			if !b.mountEngine.AuthorizePath(m.RelPath, mount.OpRead, "code").Allowed {
				continue
			}
			key := fmt.Sprintf("%s:%d:%s:%s", m.RelPath, m.StartLine, m.Kind, m.Name)
			if seenKey[key] {
				continue
			}
			seenKey[key] = true
			out = append(out, m)
			if len(out) >= limit {
				break
			}
		}
		return rows.Err()
	}

	// Pass 1: Exact / prefix name match (highest precision, production code first).
	if rows, err := b.cacheDB.Query(`
		SELECT s.rel_path, s.name, s.kind, s.start_line, s.end_line, s.signature
		FROM repo_symbols s
		LEFT JOIN repo_files rf ON rf.rel_path = s.rel_path
		WHERE LOWER(s.name) = LOWER(?) OR LOWER(s.name) LIKE LOWER(?)
		ORDER BY
			CASE WHEN LOWER(s.name) = LOWER(?) THEN 0 ELSE 1 END,
			COALESCE(rf.is_test, 0) ASC,
			COALESCE(rf.rank_score, 0) DESC,
			s.rel_path ASC, s.start_line ASC
		LIMIT ?
	`, q, q+"%", q, limit*3); err == nil {
		_ = appendRows(rows)
	}

	// Pass 2: FTS5 full-text match across name, signature, rel_path, kind.
	if len(out) < limit && ftsExpr != "" {
		if rows, err := b.cacheDB.Query(`
			SELECT s.rel_path, s.name, s.kind, s.start_line, s.end_line, s.signature
			FROM repo_symbols_fts f
			JOIN repo_symbols s ON s.id = f.rowid
			LEFT JOIN repo_files rf ON rf.rel_path = s.rel_path
			WHERE repo_symbols_fts MATCH ?
			ORDER BY COALESCE(rf.is_test, 0) ASC, rank ASC, COALESCE(rf.rank_score, 0) DESC
			LIMIT ?
		`, ftsExpr, limit*3); err == nil {
			_ = appendRows(rows)
		}
	}

	return out, nil
}

func (b *Builder) lookupSymbolsFallback(q, pathPrefix, kind string, limit int) ([]SymbolMatch, error) {
	files, _, err := b.loadAndRefresh()
	if err != nil {
		return nil, err
	}
	ql := strings.ToLower(q)
	var out []SymbolMatch
	for _, f := range files {
		if pathPrefix != "" && f.RelPath != pathPrefix && !strings.HasPrefix(f.RelPath, pathPrefix+"/") {
			continue
		}
		if !b.mountEngine.AuthorizePath(f.RelPath, mount.OpRead, "code").Allowed {
			continue
		}
		for _, t := range f.Tags {
			if kind != "" && strings.ToLower(t.Kind) != kind {
				continue
			}
			if strings.Contains(strings.ToLower(t.Name), ql) || strings.Contains(strings.ToLower(t.Signature), ql) {
				out = append(out, SymbolMatch{
					RelPath:   f.RelPath,
					Name:      t.Name,
					Kind:      t.Kind,
					StartLine: t.Line,
					Signature: t.Signature,
				})
				if len(out) >= limit {
					return out, nil
				}
			}
		}
	}
	return out, nil
}

func buildFTSQueryExpr(raw string) string {
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	if len(tokens) == 0 {
		return ""
	}
	parts := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		parts = append(parts, `"`+tok+`"*`)
	}
	return strings.Join(parts, " AND ")
}
