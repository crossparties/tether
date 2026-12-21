package repomap

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/crossparties/tether/internal/mount"
)

// ExtractFileOutline returns a compact, line-numbered symbol outline for one authorized file.
// It queries normalized repo_symbols in cache.db first (if available) and falls back to
// pure-Go AST/scanner extraction when cache.db is absent or stale.
func ExtractFileOutline(workspace, relPath string, cacheDB *sql.DB, mountEng *mount.Engine, maxBytes int) string {
	ws := strings.TrimSpace(workspace)
	if ws == "" {
		ws = "."
	}
	if abs, err := filepath.Abs(ws); err == nil {
		ws = abs
	}
	if mountEng == nil {
		mountEng = mount.NewEngine(ws)
	}
	dec := mountEng.AuthorizePath(relPath, mount.OpRead, "code")
	if !dec.Allowed || dec.IsDir {
		return ""
	}
	relSlash := dec.RelPath
	if maxBytes <= 0 {
		maxBytes = 2400
	}

	// Fast-path: normalized repo_symbols table in cache.db v2 (if present & fresh by mtime).
	if cacheDB != nil {
		info, statErr := os.Stat(dec.CanonicalPath)
		if statErr == nil && info.Mode().IsRegular() {
			var cachedMtime int64
			err := cacheDB.QueryRow(`SELECT mtime_ns FROM repo_files WHERE rel_path = ?`, relSlash).Scan(&cachedMtime)
			if err == nil && cachedMtime == info.ModTime().UnixNano() {
				rows, qerr := cacheDB.Query(`
					SELECT kind, name, signature, start_line, end_line
					FROM repo_symbols
					WHERE rel_path = ?
					ORDER BY start_line ASC, id ASC
				`, relSlash)
				if qerr == nil {
					defer rows.Close()
					var b strings.Builder
					for rows.Next() {
						var kind, name, sig string
						var startLine, endLine int
						if sErr := rows.Scan(&kind, &name, &sig, &startLine, &endLine); sErr != nil {
							break
						}
						line := formatOutlineLine(kind, name, sig, startLine, endLine)
						if b.Len()+len(line) > maxBytes {
							b.WriteString("... (more symbols omitted)\n")
							break
						}
						b.WriteString(line)
					}
					if b.Len() > 0 {
						return strings.TrimRight(b.String(), "\n")
					}
				}
			}
		}
	}

	// Fallback: direct pure-Go parser on the single target file.
	lang := detectLanguage(relSlash)
	if lang == "" {
		return ""
	}
	info, err := os.Stat(dec.CanonicalPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxRepoMapFileSize {
		return ""
	}
	src, err := os.ReadFile(dec.CanonicalPath)
	if err != nil {
		return ""
	}
	tags, _ := extractTags(relSlash, lang, src)
	if len(tags) == 0 {
		return ""
	}
	var b strings.Builder
	for _, t := range tags {
		line := formatOutlineLine(t.Kind, t.Name, t.Signature, t.Line, 0)
		if b.Len()+len(line) > maxBytes {
			b.WriteString("... (more symbols omitted)\n")
			break
		}
		b.WriteString(line)
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatOutlineLine(kind, name, sig string, startLine, endLine int) string {
	label := strings.TrimSpace(sig)
	if label == "" {
		label = strings.TrimSpace(kind + " " + name)
	}
	if len(label) > 120 {
		label = label[:119] + "…"
	}
	if endLine > startLine {
		return fmt.Sprintf("  L%d-%d [%s] %s\n", startLine, endLine, kind, label)
	}
	if startLine > 0 {
		return fmt.Sprintf("  L%d [%s] %s\n", startLine, kind, label)
	}
	return fmt.Sprintf("  [%s] %s\n", kind, label)
}
