package repomap

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crossparties/tether/internal/core"
)

func TestNormalizedCacheV2RankingLookupAndDelta(t *testing.T) {
	ws := t.TempDir()

	// Create a heavy test mock file with 25 symbols and ubiquitous names (Close/String/Error)
	// plus two real production files (core/engine.go and api/handler.go) referencing each other.
	var heavyTest strings.Builder
	heavyTest.WriteString("package core\n\n")
	for i := 0; i < 25; i++ {
		fmt.Fprintf(&heavyTest, "type MockStub%d struct{}\nfunc (MockStub%d) Close() error { return nil }\n", i, i)
	}

	files := map[string]string{
		"core/engine.go": strings.Join([]string{
			"package core",
			"",
			"type TokenBudgetEngine struct {",
			"\tMaxTokens int",
			"}",
			"",
			"func NewTokenBudgetEngine(limit int) *TokenBudgetEngine { return &TokenBudgetEngine{MaxTokens: limit} }",
			"func (e *TokenBudgetEngine) AllocateWindow(used int) int { return e.MaxTokens - used }",
		}, "\n") + "\n",
		"api/handler.go": strings.Join([]string{
			"package api",
			"",
			"func HandleTelemetrySummary(eng *TokenBudgetEngine) int {",
			"\treturn eng.AllocateWindow(100)",
			"}",
		}, "\n") + "\n",
		"core/heavy_mock_test.go": heavyTest.String(),
		"secret/vault.go":         "package secret\nfunc VaultMasterSecret() string { return \"topsecret\" }\n",
	}

	for rel, body := range files {
		full := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	// Ignore secret/ via .tether/ignore
	if err := os.WriteFile(filepath.Join(ws, ".tether", "ignore"), []byte("secret/\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Symlink escape must never be indexed or returned by code_lookup.
	outside := filepath.Join(t.TempDir(), "leak.go")
	_ = os.WriteFile(outside, []byte("package evil\nfunc OutsideSymlinkSymbol() {}\n"), 0o644)
	_ = os.Symlink(outside, filepath.Join(ws, "symlink_leak.go"))

	builder := NewBuilder(ws, eng.CacheDB(), eng.Mount())
	stats, err := builder.Refresh()
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if stats.TotalFiles != 3 || stats.ParsedFiles != 3 {
		t.Fatalf("expected 3 authorized source files parsed, got %+v", stats)
	}

	// 1. Verify normalized SQLite tables populated & CacheIndexStats prioritizes production files over _test.go!
	cacheStats, err := eng.CacheIndexStats()
	if err != nil {
		t.Fatalf("CacheIndexStats: %v", err)
	}
	if cacheStats.RepoFiles != 3 || cacheStats.RepoSymbols == 0 || cacheStats.WorkspaceFiles < 3 {
		t.Fatalf("unexpected CacheIndexStats: %+v", cacheStats)
	}
	if len(cacheStats.TopRankedFiles) < 2 {
		t.Fatalf("expected >= 2 top ranked files, got %+v", cacheStats.TopRankedFiles)
	}
	if cacheStats.TopRankedFiles[0].IsTest || cacheStats.TopRankedFiles[1].IsTest {
		t.Fatalf("production files MUST rank above _test.go mocks; got top=%+v", cacheStats.TopRankedFiles)
	}

	// 2. Verify LookupSymbols (code_lookup) finds exact, FTS, kind-filtered, and path-filtered matches.
	hits, err := builder.LookupSymbols("TokenBudgetEngine", "", "", 10)
	if err != nil || len(hits) == 0 || hits[0].RelPath != "core/engine.go" {
		t.Fatalf("expected TokenBudgetEngine in core/engine.go, err=%v hits=%+v", err, hits)
	}

	funcHits, err := builder.LookupSymbols("AllocateWindow", "core", "method", 10)
	if err != nil || len(funcHits) == 0 || funcHits[0].Name != "AllocateWindow" {
		// Go receiver methods may be tagged "func" or "method"; verify kind filtering with actual kind.
		allAlloc, _ := builder.LookupSymbols("AllocateWindow", "core", "", 10)
		if len(allAlloc) == 0 {
			t.Fatalf("expected AllocateWindow under core/, got none")
		}
		kindFiltered, kerr := builder.LookupSymbols("AllocateWindow", "core", allAlloc[0].Kind, 10)
		if kerr != nil || len(kindFiltered) == 0 {
			t.Fatalf("expected kind-filtered lookup to match, err=%v hits=%+v", kerr, kindFiltered)
		}
	}

	// 3. Verify 5-point security: ignored secret/ and symlink escape MUST NEVER appear in LookupSymbols.
	if leakHits, _ := builder.LookupSymbols("VaultMasterSecret", "", "", 10); len(leakHits) != 0 {
		t.Fatalf("LookupSymbols leaked ignored file symbol: %+v", leakHits)
	}
	if symHits, _ := builder.LookupSymbols("OutsideSymlinkSymbol", "", "", 10); len(symHits) != 0 {
		t.Fatalf("LookupSymbols leaked symlink escape symbol: %+v", symHits)
	}

	// 4. Verify SQL-backed BuildDelta pulls 1-hop neighbor (core/engine.go) when focusing on api/handler.go!
	delta := builder.BuildDelta([]string{"api/handler.go"}, nil, 400)
	if !strings.Contains(delta, "HandleTelemetrySummary") || !strings.Contains(delta, "TokenBudgetEngine") {
		t.Fatalf("expected SQL BuildDelta to include focus file + 1-hop neighbor TokenBudgetEngine, got:\n%s", delta)
	}
}
