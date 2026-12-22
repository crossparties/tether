package webui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crossparties/tether/internal/core"
)

func TestWebUIObservatoryEndpointsAndSecurityRedaction(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ws := t.TempDir()

	if err := os.WriteFile(filepath.Join(ws, "app.go"), []byte("package main\n\nfunc RunApp() error { return nil }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("# Observatory Docs\nSQLite cache status.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("SECRET_API_KEY=do-not-leak\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	srv, err := NewServer(Config{Engine: eng})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(t.Context()) })

	// 1. Unauthenticated request MUST be rejected with 401.
	unauthReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/telemetry/summary", nil)
	unauthReq.Host = "127.0.0.1"
	unauthRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated telemetry request, got %d", unauthRec.Code)
	}

	// Authenticate + grab CSRF token via /api/v1/auth/session.
	authReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/auth?token="+srv.BootstrapToken(), nil)
	authReq.Host = "127.0.0.1"
	authRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(authRec, authReq)
	cookies := authRec.Result().Cookies()

	sessReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/auth/session", nil)
	sessReq.Host = "127.0.0.1"
	for _, c := range cookies {
		sessReq.AddCookie(c)
	}
	sessRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(sessRec, sessReq)
	var sessData struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(sessRec.Body.Bytes(), &sessData)

	doJSON := func(method, path string, body any) map[string]any {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, "http://127.0.0.1"+path, rdr)
		req.Host = "127.0.0.1"
		req.Header.Set("Origin", "http://127.0.0.1")
		if sessData.CSRFToken != "" {
			req.Header.Set("X-Tether-Token", sessData.CSRFToken)
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s -> %d: %s", method, path, rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return out
	}

	// Seed telemetry data including one authorized file (app.go) and one secret file (.env).
	threadID := "th-obs-1"
	_ = eng.RecordTokenUsage(core.TokenUsageRecord{
		ThreadID:         threadID,
		TurnID:           "turn-1",
		Step:             1,
		UsageID:          "main",
		PromptTokens:     1500,
		CachedTokens:     1000,
		MissTokens:       500,
		CompletionTokens: 120,
		ContextWindow:    128000,
		AnatomyJSON:      `{"sys":400,"repomap":200,"tools":300,"chat":400,"tool_out":200,"condense":0}`,
	})
	_ = eng.RecordStepToolTrace(core.StepToolTrace{
		ThreadID:        threadID,
		TurnID:          "turn-1",
		Step:            1,
		ToolName:        "read_file",
		RelPath:         "app.go",
		OutputBytes:     240,
		OutputTokensEst: 60,
		SavedTokensEst:  180,
		WasDedupSkip:    true,
		IsReadOnly:      true,
	})
	_ = eng.RecordStepToolTrace(core.StepToolTrace{
		ThreadID:        threadID,
		TurnID:          "turn-1",
		Step:            2,
		ToolName:        "read_file",
		RelPath:         ".env",
		OutputBytes:     40,
		OutputTokensEst: 10,
		IsError:         true,
		IsReadOnly:      true,
	})

	// 2. GET /api/v1/telemetry/summary returns anatomy, waterfall, hot_files (WITHOUT .env!).
	sum := doJSON(http.MethodGet, "/api/v1/telemetry/summary?thread_id="+threadID, nil)
	sumBytes, _ := json.Marshal(sum)
	if strings.Contains(string(sumBytes), `".env"`) {
		t.Fatalf("telemetry summary leaked secret path .env: %s", string(sumBytes))
	}
	if !strings.Contains(string(sumBytes), `"app.go"`) {
		t.Fatalf("expected app.go in telemetry summary hot_files: %s", string(sumBytes))
	}
	anatomyMap, _ := sum["latest_anatomy"].(map[string]any)
	if anatomyMap == nil || anatomyMap["sys"].(float64) != 400 {
		t.Fatalf("expected decoded latest_anatomy.sys=400, got %v", sum["latest_anatomy"])
	}

	// 3. GET /api/v1/telemetry/traces redacts disallowed target path (.env -> [redacted]).
	tr := doJSON(http.MethodGet, "/api/v1/telemetry/traces?thread_id="+threadID+"&turn_id=turn-1", nil)
	trBytes, _ := json.Marshal(tr)
	if strings.Contains(string(trBytes), `".env"`) || !strings.Contains(string(trBytes), `"[redacted]"`) {
		t.Fatalf("expected .env redacted in telemetry traces, got: %s", string(trBytes))
	}

	// 4. POST /api/v1/cache/reindex & GET /api/v1/cache/status
	reidx := doJSON(http.MethodPost, "/api/v1/cache/reindex", nil)
	if reidx["kb_indexed"].(float64) < 1 {
		t.Fatalf("expected kb_indexed >= 1 from cache reindex, got %v", reidx)
	}
	cStat := doJSON(http.MethodGet, "/api/v1/cache/status", nil)
	if cStat["repo_files"].(float64) < 1 || cStat["repo_symbols"].(float64) < 1 {
		t.Fatalf("expected indexed repo_files & repo_symbols in cache status, got %v", cStat)
	}

	// 5. POST /api/v1/telemetry/prune succeeds cleanly.
	pruneRes := doJSON(http.MethodPost, "/api/v1/telemetry/prune", map[string]int{"max_age_days": 14, "max_rows_per_thread": 10000})
	if _, ok := pruneRes["deleted"]; !ok {
		t.Fatalf("expected deleted count in prune response, got %v", pruneRes)
	}
}
