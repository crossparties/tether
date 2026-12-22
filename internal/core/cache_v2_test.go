package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCacheV2MigrationNormalizesKBPathsAndReconcilesOnRulesChange(t *testing.T) {
	ws := t.TempDir()
	docA := filepath.Join(ws, "docs", "guide.md")
	docSecret := filepath.Join(ws, "docs", "private.md")
	if err := os.MkdirAll(filepath.Dir(docA), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(docA, []byte("# Guide\nNormalized sqlite cache guide token.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(docSecret, []byte("# Private\nConfidential architecture blueprint secret.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	eng, err := NewEngine(ws)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	// Simulate legacy v1 cache.db containing absolute paths and user_version = 1.
	if _, err := eng.CacheDB().Exec(`DELETE FROM kb_documents`); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.CacheDB().Exec(`INSERT INTO kb_documents (file_path, chunk_index, content) VALUES (?, 0, ?)`,
		docA, "# Guide\nNormalized sqlite cache guide token.\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.CacheDB().Exec(`INSERT INTO kb_documents (file_path, chunk_index, content) VALUES (?, 0, ?)`,
		docSecret, "# Private\nConfidential architecture blueprint secret.\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.CacheDB().Exec(`PRAGMA user_version = 1;`); err != nil {
		t.Fatal(err)
	}
	if err := eng.Close(); err != nil {
		t.Fatal(err)
	}

	// Re-open triggers v1 -> v2 migration.
	eng2, err := NewEngine(ws)
	if err != nil {
		t.Fatalf("re-open NewEngine: %v", err)
	}
	defer eng2.Close()

	var ver int
	if err := eng2.CacheDB().QueryRow(`PRAGMA user_version;`).Scan(&ver); err != nil || ver != CacheSchemaVersion {
		t.Fatalf("expected cache user_version=%d, got %d (err=%v)", CacheSchemaVersion, ver, err)
	}

	// Verify stored kb_documents.file_path values are now relative POSIX paths, never absolute.
	rows, err := eng2.CacheDB().Query(`SELECT DISTINCT file_path FROM kb_documents ORDER BY file_path ASC`)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	_ = rows.Close()
	if len(paths) != 2 || paths[0] != "docs/guide.md" || paths[1] != "docs/private.md" {
		t.Fatalf("expected normalized relative KB paths [docs/guide.md docs/private.md], got %v", paths)
	}

	// Initial SearchKB populates kb_rules_hash and finds private.md before ignore rule is added.
	hitsBefore, err := eng2.SearchKB("Confidential", 5)
	if err != nil || len(hitsBefore) == 0 || hitsBefore[0].FilePath != "docs/private.md" {
		t.Fatalf("expected SearchKB to find docs/private.md before ignore, err=%v hits=%+v", err, hitsBefore)
	}
	hashBefore := eng2.GetCacheMeta("kb_rules_hash")
	if hashBefore == "" {
		t.Fatalf("expected kb_rules_hash persisted in cache_meta")
	}

	// Tighten .tether/ignore -> rules hash MUST change and SearchKB MUST reconcile & purge docs/private.md!
	if err := os.WriteFile(filepath.Join(ws, ".tether", "ignore"), []byte("docs/private.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hitsAfter, err := eng2.SearchKB("Confidential", 5)
	if err != nil {
		t.Fatalf("SearchKB after ignore: %v", err)
	}
	if len(hitsAfter) != 0 {
		t.Fatalf("expected docs/private.md purged after .tether/ignore update, got %+v", hitsAfter)
	}
	hashAfter := eng2.GetCacheMeta("kb_rules_hash")
	if hashAfter == hashBefore {
		t.Fatalf("expected kb_rules_hash to change when .tether/ignore changed")
	}
	var remaining int
	_ = eng2.CacheDB().QueryRow(`SELECT COUNT(*) FROM kb_documents WHERE file_path LIKE '%private.md'`).Scan(&remaining)
	if remaining != 0 {
		t.Fatalf("expected docs/private.md physically deleted from kb_documents, count=%d", remaining)
	}

	// Verify IndexFile also stores canonical relative path even when called with absolute path.
	if err := eng2.IndexFile(docA); err != nil {
		t.Fatalf("IndexFile: %v", err)
	}
	var absRows int
	_ = eng2.CacheDB().QueryRow(`SELECT COUNT(*) FROM kb_documents WHERE file_path = ?`, docA).Scan(&absRows)
	if absRows != 0 {
		t.Fatalf("IndexFile stored absolute path instead of canonical rel_path")
	}
	if !strings.HasPrefix(paths[0], "docs/") {
		t.Fatalf("unexpected path: %s", paths[0])
	}
}
