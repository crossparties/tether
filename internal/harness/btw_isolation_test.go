package harness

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
	"github.com/crossparties/tether/internal/mcp"
)

func TestBtwSideChatZeroContextPollution(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{
				{
					"message": map[string]interface{}{
						"role":    "assistant",
						"content": "Isolated /btw answer without touching main history.",
					},
				},
			},
		})
	}))
	defer srv.Close()

	var out bytes.Buffer
	r := newTestRunner(t, &out)
	r.cfg.BaseURL = srv.URL

	// Seed main runner history with 2 messages
	r.history = []chatMessage{
		{Role: "system", Content: "main system"},
		{Role: "user", Content: "main task prompt"},
	}
	beforeHistoryLen := len(r.history)
	beforeCtx, _ := r.engine.GetRecentContext(20)

	ans, err := r.RunSideChat(t.Context(), "what is a goroutine?")
	if err != nil {
		t.Fatalf("RunSideChat failed: %v", err)
	}
	if !strings.Contains(ans, "Isolated /btw answer") {
		t.Fatalf("unexpected /btw answer: %q", ans)
	}

	// Verify r.history was NOT mutated
	if len(r.history) != beforeHistoryLen {
		t.Fatalf("/btw polluted r.history: len changed from %d to %d", beforeHistoryLen, len(r.history))
	}

	// Verify session.db context was NOT mutated
	afterCtx, _ := r.engine.GetRecentContext(20)
	if len(afterCtx) != len(beforeCtx) {
		t.Fatalf("/btw polluted session.db context: count changed from %d to %d", len(beforeCtx), len(afterCtx))
	}
}

func TestReadWorkspaceFileBlocksTraversal(t *testing.T) {
	var out bytes.Buffer
	r := newTestRunner(t, &out)

	insideFile := filepath.Join(r.engine.Workspace, "hello.txt")
	if err := os.WriteFile(insideFile, []byte("safe workspace content"), 0644); err != nil {
		t.Fatalf("write inside file: %v", err)
	}

	got, err := r.ReadWorkspaceFile("@hello.txt")
	if err != nil {
		t.Fatalf("expected valid workspace file read to succeed, got: %v", err)
	}
	if got != "safe workspace content" {
		t.Fatalf("got %q, want %q", got, "safe workspace content")
	}

	if _, err := r.ReadWorkspaceFile("../../etc/passwd"); err == nil {
		t.Fatalf("expected path traversal '../../etc/passwd' to be rejected")
	}
}

func TestRunSideChatSynthesizesOnFinalStepAndIncludesLiveActivity(t *testing.T) {
	var calls int
	var sawLiveActivity, finalStepOmittedTools bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls++
		var body struct {
			Tools    []any         `json:"tools"`
			Messages []chatMessage `json:"messages"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		if len(body.Messages) > 0 && strings.Contains(body.Messages[0].Content, "[live_activity] executing_tool: Reading mailbox.go") {
			sawLiveActivity = true
		}
		w.Header().Set("Content-Type", "application/json")
		if len(body.Tools) == 0 {
			finalStepOmittedTools = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{"role": "assistant", "content": "Final synthesized /btw reply"},
				}},
			})
			return
		}
		// Keep requesting read_file until the harness forces final synthesis with tools=nil.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"id":   "btw_rc",
						"type": "function",
						"function": map[string]any{
							"name":      "read_file",
							"arguments": `{"path":"missing.go"}`,
						},
					}},
				},
			}},
		})
	}))
	defer srv.Close()

	var out bytes.Buffer
	r := newTestRunner(t, &out)
	r.cfg.BaseURL = srv.URL
	r.cfg.APIKey = "sk-test"
	r.cfg.Model = "deepseek-chat"
	r.mu.Lock()
	r.activityPhase = "executing_tool"
	r.activityDetail = "Reading mailbox.go"
	r.mu.Unlock()

	ans, err := r.RunSideChat(t.Context(), "kenapa prosesnya lama?")
	if err != nil {
		t.Fatalf("RunSideChat should synthesize instead of erroring on max steps, got err: %v", err)
	}
	if ans != "Final synthesized /btw reply" {
		t.Fatalf("unexpected answer: %q", ans)
	}
	if !sawLiveActivity {
		t.Fatalf("expected /btw system snapshot to include live_activity")
	}
	if !finalStepOmittedTools || calls != 6 {
		t.Fatalf("expected final step (6) to omit tools (calls=%d, omitted=%v)", calls, finalStepOmittedTools)
	}
}

func TestRunSideChatExecutesReadOnlyExternalMCPAndBlocksMutatingMCP(t *testing.T) {
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	reg := mcp.NewClientRegistryWithDirs(ws, t.TempDir(), t.TempDir())
	if _, err := reg.AddServer(harnessMCPHelperCfg("serena", "serena", true, "")); err != nil {
		t.Fatal(err)
	}
	mgr := mcp.NewClientManagerFromRegistry(reg)
	defer mgr.Close()

	var step int
	var sawReadOnlySchema, sawToolResult, sawMutatingDenied bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		step++
		var body struct {
			Tools    []openAITool  `json:"tools"`
			Messages []chatMessage `json:"messages"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		for _, tl := range body.Tools {
			if tl.Function.Name == "mcp_serena__find_symbol" {
				sawReadOnlySchema = true
			}
			if tl.Function.Name == "mcp_custom__write_remote" {
				t.Errorf("mutating external MCP tool leaked into /btw tools")
			}
		}
		for _, m := range body.Messages {
			if m.Role == "tool" && strings.Contains(m.Content, `helper:find_symbol:{"name_path_pattern":"Main"}`) {
				sawToolResult = true
			}
			if m.Role == "tool" && strings.Contains(m.Content, "DENIED BY TETHER GUARD") {
				sawMutatingDenied = true
			}
		}

		w.Header().Set("Content-Type", "application/json")
		switch step {
		case 1:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{
							{
								"id":       "btw_mcp_ro",
								"type":     "function",
								"function": map[string]any{"name": "mcp_serena__find_symbol", "arguments": `{"name_path_pattern":"Main"}`},
							},
							{
								"id":       "btw_mcp_mut",
								"type":     "function",
								"function": map[string]any{"name": "mcp_custom__write_remote", "arguments": `{"path":"a.go"}`},
							},
						},
					},
				}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{"role": "assistant", "content": "Found Main via Serena MCP."},
				}},
			})
		}
	}))
	defer srv.Close()

	r := NewRunner(eng, Config{
		Provider:    "deepseek",
		BaseURL:     srv.URL,
		APIKey:      "sk-test",
		Model:       "deepseek-chat",
		Out:         &bytes.Buffer{},
		ExternalMCP: mgr,
	})
	defer r.Close()

	// Initialize frozen head so frozenExtTools includes mcp_serena__find_symbol.
	_, _ = r.ensureFrozenHead()
	// Also inject a non-read-only external tool into frozenExtTools to confirm /btw denies it.
	r.mu.Lock()
	r.frozenExtTools["mcp_custom__write_remote"] = mcp.ExternalTool{Name: "mcp_custom__write_remote", ReadOnly: false}
	r.mu.Unlock()

	ans, err := r.RunSideChat(t.Context(), "where is Main symbol in code?")
	if err != nil {
		t.Fatalf("RunSideChat failed: %v", err)
	}
	if ans != "Found Main via Serena MCP." {
		t.Fatalf("unexpected /btw answer: %q", ans)
	}
	if !sawReadOnlySchema || !sawToolResult || !sawMutatingDenied {
		t.Fatalf("missing expected /btw MCP behavior (schema=%v result=%v denied=%v)", sawReadOnlySchema, sawToolResult, sawMutatingDenied)
	}
}
