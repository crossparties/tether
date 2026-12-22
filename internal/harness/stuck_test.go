package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/crossparties/tether/internal/core"
)

func TestSanitizeBriefTextRedactsSecretsAndUTF8Safe(t *testing.T) {
	raw := "curl -H 'Authorization: Bearer supersecretTOKEN12345' --data '{\"api_key\":\"sk-1234567890abcdef\"}' API_KEY=mysecretvalue 🚀🔥日本語テスト"
	got := SanitizeBriefText(raw, 90)
	if strings.Contains(got, "supersecretTOKEN12345") || strings.Contains(got, "sk-1234567890abcdef") || strings.Contains(got, "mysecretvalue") {
		t.Fatalf("expected secrets to be redacted, got %q", got)
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("expected redaction marker, got %q", got)
	}
	if len([]rune(got)) > 90 {
		t.Fatalf("expected <= 90 runes, got %d (%q)", len([]rune(got)), got)
	}
}

func TestStuckErrorResumableNudgeViaTailNoticeAndZeroOrphanHistory(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	var calls atomic.Int32
	var sawInTurnWarning atomic.Bool
	var sawResumeTailNotice atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := calls.Add(1)
		var body struct {
			Messages []chatMessage `json:"messages"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		for _, m := range body.Messages {
			if m.Role == "tool" && strings.Contains(m.Content, "[TETHER HARNESS WARNING:") {
				sawInTurnWarning.Store(true)
			}
			if n == 4 && m.Role == "user" && strings.Contains(m.Content, "Previous turn paused because you repeated") {
				sawResumeTailNotice.Store(true)
			}
		}

		w.Header().Set("Content-Type", "application/json")
		if n <= 3 {
			// Repeat identical non-read-only tool call 3 times to trigger Tier 1 warning on #2 and Tier 2 soft pause on #3.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":   "call_cmd_" + string(rune('0'+n)),
							"type": "function",
							"function": map[string]any{
								"name":      "run_command",
								"arguments": `{"command":"echo fail && exit 1"}`,
							},
						}},
					},
				}},
			})
			return
		}
		// On resume ("continue"), model self-corrects cleanly.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message": map[string]any{
					"role":    "assistant",
					"content": "Recovered with a different strategy.",
				},
			}},
		})
	}))
	defer srv.Close()

	r := NewRunner(eng, Config{
		Provider: "deepseek",
		BaseURL:  srv.URL,
		APIKey:   "sk-test",
		Model:    "deepseek-chat",
		Out:      &bytes.Buffer{},
	})
	r.execTool = func(tc toolCall) string {
		return "exit status 1: build failed"
	}

	var activities []TurnActivity
	r.SetOnEvent(func(kind, detail string) {
		if kind == "turn.activity" {
			var act TurnActivity
			if json.Unmarshal([]byte(detail), &act) == nil {
				activities = append(activities, act)
			}
		}
	})

	_, err = r.Run(context.Background(), "fix build")
	var se *StuckError
	if !errors.As(err, &se) {
		t.Fatalf("expected *StuckError, got %T: %v", err, err)
	}
	if !se.Resumable || se.Tool != "run_command" || se.Repeat != 3 {
		t.Fatalf("unexpected StuckError fields: %+v", se)
	}
	if !sawInTurnWarning.Load() {
		t.Fatalf("expected Tier 1 in-turn warning on non-read-only repetition #2 before pausing")
	}
	if len(activities) == 0 {
		t.Fatalf("expected turn.activity events during run")
	}

	// Verify r.history ends cleanly on tool outcome (0 orphans, no synthetic user/system message).
	r.mu.RLock()
	histLen := len(r.history)
	lastRole := r.history[histLen-1].Role
	r.mu.RUnlock()
	if lastRole != "tool" {
		t.Fatalf("expected r.history to end cleanly on role=tool, got %q", lastRole)
	}

	// Resume via normal "continue" prompt: tail notice must be injected cleanly and turn completes.
	ans, err := r.Run(context.Background(), "continue")
	if err != nil {
		t.Fatalf("resume continue failed: %v", err)
	}
	if !strings.Contains(ans, "Recovered") {
		t.Fatalf("unexpected resume reply: %q", ans)
	}
	if !sawResumeTailNotice.Load() {
		t.Fatalf("expected corrective nudge to be delivered via pendingTailNotices on resume turn")
	}
}

func TestOscillationCycleInTurnWarningAndSoftPause(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	var step atomic.Int32
	var sawCycleWarning atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := step.Add(1)
		var body struct {
			Messages []chatMessage `json:"messages"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		for _, m := range body.Messages {
			if m.Role == "tool" && strings.Contains(m.Content, "oscillating 2-step tool cycle") {
				sawCycleWarning.Store(true)
			}
		}

		w.Header().Set("Content-Type", "application/json")
		// Alternate A -> B -> A -> B -> A -> B (period 2; 3 full cycles = 6 steps).
		cmd := `{"command":"cmd-A"}`
		if n%2 == 0 {
			cmd = `{"command":"cmd-B"}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"id":   "call_cyc_" + string(rune('0'+n)),
						"type": "function",
						"function": map[string]any{
							"name":      "run_command",
							"arguments": cmd,
						},
					}},
				},
			}},
		})
	}))
	defer srv.Close()

	r := NewRunner(eng, Config{
		Provider: "deepseek",
		BaseURL:  srv.URL,
		APIKey:   "sk-test",
		Model:    "deepseek-chat",
		Out:      &bytes.Buffer{},
	})
	r.execTool = func(tc toolCall) string {
		return "ok:" + tc.Function.Arguments
	}

	_, err = r.Run(context.Background(), "break oscillation")
	var se *StuckError
	if !errors.As(err, &se) {
		t.Fatalf("expected *StuckError for oscillating cycle, got %v", err)
	}
	if se.Kind != "cycle_repeat" || !se.Resumable {
		t.Fatalf("expected cycle_repeat resumable StuckError, got %+v", se)
	}
	if !sawCycleWarning.Load() {
		t.Fatalf("expected Tier 1 oscillation cycle warning before soft pause")
	}
}

func TestMessageCrewStuckDetectionAbortsAndReleasesLease(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "target.go"), []byte("package main\n"), 0644)
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	var crewCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := crewCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			// Initial CreateCrew turn succeeds cleanly so lease stays held.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "stop",
					"message":       map[string]any{"role": "assistant", "content": "ready"},
				}},
			})
			return
		}
		// Follow-up MessageCrew loops identically 3 times.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"id":   "call_crew_" + string(rune('0'+n)),
						"type": "function",
						"function": map[string]any{
							"name":      "read_file",
							"arguments": `{"path":"target.go"}`,
						},
					}},
				},
			}},
		})
	}))
	defer srv.Close()

	mainRunner := NewRunner(eng, Config{
		Provider: "deepseek",
		BaseURL:  srv.URL,
		APIKey:   "sk-test",
		Model:    "deepseek-chat",
		Out:      &bytes.Buffer{},
	})

	created, err := mainRunner.CreateCrew(context.Background(), CrewCreateRequest{
		Name:       "worker",
		Task:       "start",
		LeaseFiles: []string{"target.go"},
	})
	if err != nil {
		t.Fatalf("CreateCrew failed: %v", err)
	}

	_, err = mainRunner.MessageCrew(context.Background(), created.CrewID, "keep working")
	var se *StuckError
	if !errors.As(err, &se) {
		t.Fatalf("expected *StuckError from MessageCrew, got %v", err)
	}
	if se.Resumable {
		t.Fatalf("expected Crew StuckError to be non-resumable, got %+v", se)
	}

	// Verify lease was released immediately by MessageCrew abortCrew.
	if active, lerr := eng.Mount().ListActiveLeases(); lerr != nil || len(active) != 0 {
		t.Fatalf("expected all leases to be released after Crew stuck_detection, active=%+v err=%v", active, lerr)
	}
}

func TestRunnerTier0SelfIdentityVersionRuntimeAndAntiRecursion(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	r := NewRunner(eng, Config{
		Version: core.AppVersion,
		Runtime: "web",
		Out:     &bytes.Buffer{},
	})
	head, _ := r.ensureFrozenHead()
	wantIdentity := "You are Tether v" + core.AppVersion + " (runtime: web)"
	if !strings.Contains(head, wantIdentity) {
		t.Fatalf("expected Tier 0 system prompt to contain %q, got:\n%s", wantIdentity, head)
	}
	if !strings.Contains(head, "never invoke the `tether` CLI recursively") {
		t.Fatalf("expected Tier 0 system prompt to contain anti-recursion rule, got:\n%s", head)
	}
}

func TestCondenserDefaultDoesNotTriggerAtLowTokenPressure(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	r := NewRunner(eng, Config{Out: &bytes.Buffer{}})
	msgs := []chatMessage{{Role: "system", Content: "sys"}}
	// 80 lightweight events (~10% of 128k window) must NOT prematurely burn KV-cache.
	for i := 0; i < 40; i++ {
		msgs = append(msgs,
			chatMessage{Role: "user", Content: "check file"},
			chatMessage{Role: "assistant", Content: "looks good"},
		)
	}
	if should, why := r.ShouldCondense(msgs); should {
		t.Fatalf("expected default condenser NOT to trigger at low token pressure (80 small msgs), got reason=%q", why)
	}

	// Explicit CondenseMaxEvents override must still be respected.
	rExplicit := NewRunner(eng, Config{CondenseMaxEvents: 6, Out: &bytes.Buffer{}})
	if should, _ := rExplicit.ShouldCondense(msgs[:8]); !should {
		t.Fatalf("expected explicit CondenseMaxEvents=6 to trigger condensation")
	}
}

func TestMultiToolBatchWarnsOnSecondRepeatAndPausesOnThird(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	var calls atomic.Int32
	var sawWarningOnRound3 atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := calls.Add(1)
		var body struct {
			Messages []chatMessage `json:"messages"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		if n == 3 {
			for _, m := range body.Messages {
				if m.Role == "tool" && strings.Contains(m.Content, "[TETHER HARNESS WARNING:") {
					sawWarningOnRound3.Store(true)
				}
			}
		}
		// Each round invokes 2 tools: the same run_command(grep) + a different 2nd read_file.
		// Previously callStreak reset to 1 every round so NO warning was injected on round 2
		// and pause was delayed until round 4+.
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{
						{
							"id":   "call_grep_" + string(rune('0'+n)),
							"type": "function",
							"function": map[string]any{
								"name":      "run_command",
								"arguments": `{"command":"grep -rn FindMailboxByID ."}`,
							},
						},
						{
							"id":   "call_read_" + string(rune('0'+n)),
							"type": "function",
							"function": map[string]any{
								"name":      "read_file",
								"arguments": `{"path":"file_` + string(rune('0'+n)) + `.go"}`,
							},
						},
					},
				},
			}},
		})
	}))
	defer srv.Close()

	r := NewRunner(eng, Config{
		Provider: "deepseek",
		BaseURL:  srv.URL,
		APIKey:   "sk-test",
		Model:    "deepseek-chat",
		Out:      &bytes.Buffer{},
	})
	r.execTool = func(tc toolCall) string {
		if tc.Function.Name == "run_command" {
			return "repo.go:42: func FindMailboxByID(ctx, id, orgID)"
		}
		return "package pkg // " + tc.Function.Arguments
	}

	_, err = r.Run(context.Background(), "Analyze repo")
	var se *StuckError
	if !errors.As(err, &se) {
		t.Fatalf("expected StuckError pause on 3rd repeat, got: %v", err)
	}
	if se.Repeat != 3 || !se.Resumable {
		t.Fatalf("unexpected StuckError: %+v", se)
	}
	if gotCalls := calls.Load(); gotCalls != 3 {
		t.Fatalf("expected pause after 3 rounds, got %d rounds", gotCalls)
	}
	if !sawWarningOnRound3.Load() {
		t.Fatalf("expected [TETHER HARNESS WARNING:] injected after 2nd identical run_command in 2-tool batch")
	}
}

func TestMutationResetsSeenCallCounts(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch n {
		case 1, 3, 5:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":   "call_test_" + string(rune('0'+n)),
							"type": "function",
							"function": map[string]any{
								"name":      "run_command",
								"arguments": `{"command":"go test ./..."}`,
							},
						}},
					},
				}},
			})
		case 2, 4:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":   "call_edit_" + string(rune('0'+n)),
							"type": "function",
							"function": map[string]any{
								"name":      "edit_file",
								"arguments": `{"path":"main.go","old_str":"a","new_str":"b"}`,
							},
						}},
					},
				}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "stop",
					"message": map[string]any{
						"role":    "assistant",
						"content": "All edits verified.",
					},
				}},
			})
		}
	}))
	defer srv.Close()

	r := NewRunner(eng, Config{
		Provider: "deepseek",
		BaseURL:  srv.URL,
		APIKey:   "sk-test",
		Model:    "deepseek-chat",
		Out:      &bytes.Buffer{},
	})
	r.execTool = func(tc toolCall) string {
		if tc.Function.Name == "edit_file" {
			return "ok: edited main.go"
		}
		return "ok all tests passed"
	}

	reply, err := r.Run(context.Background(), "Edit and test")
	if err != nil {
		t.Fatalf("expected edit->test cycle not to trip stuck_detection, got err: %v", err)
	}
	if reply != "All edits verified." {
		t.Fatalf("unexpected reply: %q", reply)
	}
}

func TestDetectOscillationCyclePeriodsUpTo12(t *testing.T) {
	// Period-9 cycle matching real xavail-monorepo session.db loop
	unit := []string{"s1", "s2", "s3", "s4", "s5", "s6", "s7", "s8", "s9"}
	hist := append(append([]string(nil), unit...), unit...)
	p, cycles := detectOscillationCycle(hist)
	if p != 9 || cycles != 2 {
		t.Fatalf("expected period=9 cycles=2, got period=%d cycles=%d", p, cycles)
	}
	hist = append(hist, unit...)
	p, cycles = detectOscillationCycle(hist)
	if p != 9 || cycles != 3 {
		t.Fatalf("expected period=9 cycles=3, got period=%d cycles=%d", p, cycles)
	}
}

func TestCommandFamilySpinWarnsAndPauses(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	tokens := []string{
		"sql.ErrNoRows", "return nil, nil", "return &m, nil", "organization_id",
		"apperror.NewInternal", "QueryRowContext", "Scan", "var m model.Mailbox",
		"err :=", "if err != nil", "SELECT id", "FROM mailboxes",
	}

	var calls atomic.Int32
	var sawFamilyWarn atomic.Bool
	var sawWireLeak atomic.Bool
	var sawDispatchMeta atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := int(calls.Add(1))
		var rawBody map[string]any
		_ = json.NewDecoder(req.Body).Decode(&rawBody)
		if msgs, ok := rawBody["messages"].([]any); ok {
			for _, m := range msgs {
				if mm, ok := m.(map[string]any); ok {
					if _, leaked := mm["visibility"]; leaked {
						sawWireLeak.Store(true)
					}
					if _, leaked := mm["display_content"]; leaked {
						sawWireLeak.Store(true)
					}
					if c, ok := mm["content"].(string); ok && strings.Contains(c, "same piped base command 6 times") {
						sawFamilyWarn.Store(true)
					}
				}
			}
		}

		// Replay exact xavail-monorepo pattern: 2 piped grep -c calls per round on the same base command
		t1 := tokens[((n-1)*2)%len(tokens)]
		t2 := tokens[((n-1)*2+1)%len(tokens)]
		base := `cd /tmp/repo && grep -rn "FindMailboxByID" -A 14 repository.go`
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{
						{
							"id":   "call_a_" + string(rune('a'+n)),
							"type": "function",
							"function": map[string]any{
								"name":      "run_command",
								"arguments": `{"command":"` + strings.ReplaceAll(base, `"`, `\"`) + ` | grep -c \"` + t1 + `\""}`,
							},
						},
						{
							"id":   "call_b_" + string(rune('a'+n)),
							"type": "function",
							"function": map[string]any{
								"name":      "run_command",
								"arguments": `{"command":"` + strings.ReplaceAll(base, `"`, `\"`) + ` | grep -c \"` + t2 + `\""}`,
							},
						},
					},
				},
			}},
		})
	}))
	defer srv.Close()

	r := NewRunner(eng, Config{
		Provider: "deepseek",
		BaseURL:  srv.URL,
		APIKey:   "sk-test",
		Model:    "deepseek-chat",
		Out:      &bytes.Buffer{},
	})
	r.SetOnEvent(func(kind, detail string) {
		if kind == "turn.activity" {
			var act TurnActivity
			if json.Unmarshal([]byte(detail), &act) == nil && act.Step > 0 && act.PromptPreview != "" && act.Model == "deepseek-chat" {
				sawDispatchMeta.Store(true)
			}
		}
	})
	r.execTool = func(tc toolCall) string {
		return "1\n"
	}

	_, err = r.Run(context.Background(), "Analyze repo")
	var se *StuckError
	if !errors.As(err, &se) {
		t.Fatalf("expected StuckError family_spin pause, got: %v", err)
	}
	if se.Kind != "family_spin" || !se.Resumable {
		t.Fatalf("expected resumable family_spin, got %+v", se)
	}
	if got := calls.Load(); got != 5 {
		t.Fatalf("expected pause on round 5 (10 calls), got %d rounds", got)
	}
	if !sawFamilyWarn.Load() {
		t.Fatalf("expected warning at 6th piped base command call")
	}
	if sawWireLeak.Load() {
		t.Fatalf("UI-only persistence metadata leaked into outbound LLM request")
	}
	if !sawDispatchMeta.Load() {
		t.Fatalf("expected TurnActivity to carry Step, Model, and PromptPreview")
	}

	// Verify persisted events carry visibility/channel metadata in SQLite
	evs, err := eng.ListThreadEvents(r.ThreadID(), 20)
	if err != nil || len(evs) == 0 {
		t.Fatalf("ListThreadEvents: %v (len=%d)", err, len(evs))
	}
	var foundUserVisible, foundToolProcess bool
	for _, ev := range evs {
		var p map[string]any
		if json.Unmarshal([]byte(ev.PayloadJSON), &p) == nil {
			if ev.Role == "user" && p["visibility"] == "visible" {
				foundUserVisible = true
			}
			if ev.Role == "tool" && p["visibility"] == "process" && p["channel"] == "background" {
				foundToolProcess = true
			}
		}
	}
	if !foundUserVisible || !foundToolProcess {
		t.Fatalf("expected persisted visibility flags (user=%v, tool=%v)", foundUserVisible, foundToolProcess)
	}
}

func TestDuplicateInspectionShortCircuitAndLiveActivityPreservation(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	// Verify MCP tool formatting includes server, tool, and key argument.
	gotFmt := FormatToolActivity("mcp_serena__find_symbol", map[string]any{
		"name_path_pattern": "FindMailboxByID",
	})
	if gotFmt != "serena: find_symbol (FindMailboxByID)" {
		t.Fatalf("unexpected MCP FormatToolActivity: %q", gotFmt)
	}

	var llmCalls atomic.Int32
	var execCount atomic.Int32
	var sawSkippedWarning atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := llmCalls.Add(1)
		var body struct {
			Messages []chatMessage `json:"messages"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		if n == 3 {
			for _, m := range body.Messages {
				if m.Role == "tool" && strings.Contains(m.Content, "Duplicate command skipped") {
					sawSkippedWarning.Store(true)
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch n {
		case 1, 2:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":   "call_dup_" + string(rune('0'+n)),
							"type": "function",
							"function": map[string]any{
								"name":      "run_command",
								"arguments": `{"command":"cd /tmp && grep -rn \"ListThreads\" controller.go"}`,
							},
						}},
					},
				}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "stop",
					"message": map[string]any{
						"role":    "assistant",
						"content": "Synthesized answer.",
					},
				}},
			})
		}
	}))
	defer srv.Close()

	r := NewRunner(eng, Config{
		Provider: "deepseek",
		BaseURL:  srv.URL,
		APIKey:   "sk-test",
		Model:    "deepseek-chat",
		Out:      &bytes.Buffer{},
	})
	var actMu sync.Mutex
	var details []string
	r.SetOnEvent(func(kind, detail string) {
		if kind == "turn.activity" {
			var a TurnActivity
			if json.Unmarshal([]byte(detail), &a) == nil {
				actMu.Lock()
				details = append(details, a.Detail)
				actMu.Unlock()
			}
		}
	})
	r.execTool = func(tc toolCall) string {
		execCount.Add(1)
		return "78:func ListThreads() {}"
	}

	reply, err := r.Run(context.Background(), "Inspect ListThreads")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if reply != "Synthesized answer." {
		t.Fatalf("unexpected reply: %q", reply)
	}
	if got := execCount.Load(); got != 1 {
		t.Fatalf("expected duplicate inspection command to execute only once, executed %d times", got)
	}
	if !sawSkippedWarning.Load() {
		t.Fatalf("expected concise Duplicate command skipped warning on 2nd repeat")
	}

	actMu.Lock()
	defer actMu.Unlock()
	sawConcreteStep := false
	for _, d := range details {
		if strings.HasPrefix(d, "Waiting for deepseek-chat") {
			t.Fatalf("live activity detail was overwritten with generic %q (all=%v)", d, details)
		}
		if strings.Contains(d, "Analyzing: Running $ cd /tmp") {
			sawConcreteStep = true
		}
	}
	if !sawConcreteStep {
		t.Fatalf("expected concrete step detail describing previous tool, got: %v", details)
	}
}

func TestMidTurnCondensationResetsDuplicateReadCacheAndStuckCount(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	bigPadding := strings.Repeat("x", 9000)
	var llmCalls atomic.Int32
	var mailboxReads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Tools    []any         `json:"tools"`
			Messages []chatMessage `json:"messages"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		// Condensation summarizer call passes no tools.
		if len(body.Tools) == 0 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{"role": "assistant", "content": "## Condensed Summary\nEarlier reads summarized."},
				}},
			})
			return
		}
		n := llmCalls.Add(1)
		switch {
		case n == 1:
			// Initial read of mailbox.go
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":       "c1",
							"type":     "function",
							"function": map[string]any{"name": "read_file", "arguments": `{"path":"mailbox.go"}`},
						}},
					},
				}},
			})
		case n >= 2 && n <= 8:
			// Inflate context so mid-turn condensation triggers.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":       "c_big_" + string(rune('0'+n)),
							"type":     "function",
							"function": map[string]any{"name": "read_file", "arguments": `{"path":"big_` + string(rune('0'+n)) + `.go"}`},
						}},
					},
				}},
			})
		case n == 9:
			// Re-read mailbox.go after condensation evicted the earlier read.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":       "c_reread",
							"type":     "function",
							"function": map[string]any{"name": "read_file", "arguments": `{"path":"mailbox.go"}`},
						}},
					},
				}},
			})
		default:
			// Verify the post-condensation re-read was NOT wrongfully skipped as duplicate.
			for _, m := range body.Messages {
				if m.Role == "tool" && m.ToolCallID == "c_reread" && strings.Contains(m.Content, "Duplicate call skipped") {
					t.Errorf("re-read after mid-turn condensation was wrongfully blocked as duplicate!")
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "stop",
					"message":       map[string]any{"role": "assistant", "content": "Done after condense."},
				}},
			})
		}
	}))
	defer srv.Close()

	r := NewRunner(eng, Config{
		Provider:            "deepseek",
		BaseURL:             srv.URL,
		APIKey:              "sk-test",
		Model:               "deepseek-chat",
		ContextWindow: 4000,
		Out:                 &bytes.Buffer{},
	})
	r.execTool = func(tc toolCall) string {
		if strings.Contains(tc.Function.Arguments, "mailbox.go") {
			mailboxReads.Add(1)
			return "package modules // mailbox"
		}
		return bigPadding
	}

	ans, err := r.Run(context.Background(), "Analyze mailbox")
	if err != nil {
		t.Fatalf("Run failed after mid-turn condensation: %v", err)
	}
	if ans != "Done after condense." {
		t.Fatalf("unexpected answer: %q", ans)
	}
	if mailboxReads.Load() != 2 {
		t.Fatalf("expected mailbox.go to execute fresh after condensation (2 reads total), got %d", mailboxReads.Load())
	}
}

func TestReadOnlyFileSpinConvergesToForcedSynthesisWithoutStuckError(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	var step atomic.Int32
	var sawFileSpinWarning, sawSynthesisCall bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := step.Add(1)
		var body struct {
			Tools    []any         `json:"tools"`
			Messages []chatMessage `json:"messages"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		for _, m := range body.Messages {
			if m.Role == "tool" && strings.Contains(m.Content, "inspected postgres.go 8 times") {
				sawFileSpinWarning = true
			}
		}
		w.Header().Set("Content-Type", "application/json")
		// When tools are omitted for forced synthesis, deliver the final answer cleanly.
		if len(body.Tools) == 0 {
			sawSynthesisCall = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{"role": "assistant", "content": "Complete audit synthesized from postgres.go."},
				}},
			})
			return
		}
		// Simulate micro-varying grep patterns on the same file (never repeating exact pattern).
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"id":   fmt.Sprintf("g_%d", n),
						"type": "function",
						"function": map[string]any{
							"name":      "grep",
							"arguments": fmt.Sprintf(`{"path":"postgres.go","pattern":"fn_%d"}`, n),
						},
					}},
				},
			}},
		})
	}))
	defer srv.Close()

	r := NewRunner(eng, Config{
		Provider: "deepseek",
		BaseURL:  srv.URL,
		APIKey:   "sk-test",
		Model:    "deepseek-chat",
		Out:      &bytes.Buffer{},
	})
	r.execTool = func(tc toolCall) string {
		return "postgres.go:10: matched " + tc.Function.Arguments
	}

	ans, err := r.Run(context.Background(), "Audit postgres.go")
	if err != nil {
		t.Fatalf("expected forced synthesis instead of StuckError on read-only file spin, got err: %v", err)
	}
	if ans != "Complete audit synthesized from postgres.go." {
		t.Fatalf("unexpected answer: %q", ans)
	}
	if !sawFileSpinWarning || !sawSynthesisCall {
		t.Fatalf("expected file-spin warning and forced tool-free synthesis (warn=%v synth=%v)", sawFileSpinWarning, sawSynthesisCall)
	}
}

func TestCondenserPreservesInspectedFilesListAndAvoidsAmnesia(t *testing.T) {
	span := []chatMessage{
		{Role: "user", Content: "Audit FE"},
		{
			Role: "assistant",
			ToolCalls: []toolCall{
				{Function: functionCall{Name: "read_file", Arguments: `{"path":"fe/src/lib/api/client.ts"}`}},
				{Function: functionCall{Name: "grep", Arguments: `{"path":"fe/src/lib/stores/auth.svelte.ts","pattern":"token"}`}},
			},
		},
		{Role: "tool", Content: "client.ts content"},
		{Role: "tool", Content: "auth.svelte.ts match"},
	}
	files := collectInspectedFiles(span)
	joined := strings.Join(files, ",")
	if !strings.Contains(joined, "fe/src/lib/api/client.ts") || !strings.Contains(joined, "fe/src/lib/stores/auth.svelte.ts") {
		t.Fatalf("collectInspectedFiles missed inspected paths: %v", files)
	}

	// Carry forward across a prior summary message.
	span2 := []chatMessage{
		{Role: "user", Content: "[Episodic Condensation Summary]\n1. Goal: Audit FE\n2. Modified Files & Line State: None\n3. Active Errors: None\n4. Rejected/Undone Changes: None\n5. Next Step: Deliver\n\n" + inspectedFilesPrefix + "fe/src/lib/api/client.ts"},
		{Role: "assistant", ToolCalls: []toolCall{{Function: functionCall{Name: "read_file", Arguments: `{"path":"fe/src/app.css"}`}}}},
	}
	files2 := collectInspectedFiles(span2)
	joined2 := strings.Join(files2, ",")
	if !strings.Contains(joined2, "fe/src/lib/api/client.ts") || !strings.Contains(joined2, "fe/src/app.css") {
		t.Fatalf("expected prior inspected files to carry forward across condensations: %v", files2)
	}
}

func TestReadOnlyBudgetCapsExplorationInTurnGuard(t *testing.T) {
	eng, err := core.NewEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	r := NewRunner(eng, Config{})
	defer r.Close()

	g := newTurnGuard()
	var gotTrig *stuckTrigger
	var sawNudge bool
	for step := 1; step <= defaultReadOnlyCapStep+2; step++ {
		msg := chatMessage{
			Role: "assistant",
			ToolCalls: []toolCall{{
				ID:       fmt.Sprintf("ro_%d", step),
				Function: functionCall{Name: "glob", Arguments: fmt.Sprintf(`{"pattern":"pkg_%d/*.go"}`, step)},
			}},
		}
		msgs, trig := g.ObserveStep(r, msg, []toolOutcome{{text: fmt.Sprintf("pkg_%d/main.go // %d bytes of distinct code", step, step)}}, []bool{false})
		if len(msgs) > 0 && strings.Contains(msgs[0].Content, "35+ read-only exploration steps") {
			sawNudge = true
		}
		if trig != nil {
			gotTrig = trig
			break
		}
	}
	if !sawNudge {
		t.Fatalf("expected read-only exploration nudge at step %d", defaultReadOnlyNudgeStep)
	}
	if gotTrig == nil || gotTrig.kind != "read_budget" || !gotTrig.readOnly {
		t.Fatalf("expected read_budget readOnly trigger at cap %d, got: %+v", defaultReadOnlyCapStep, gotTrig)
	}
}

func TestSemicolonInspectionShellPreservesDedupReadOnlyAndEventSeq(t *testing.T) {
	// Verify security boundaries remain strict when allowing semicolon-separated read-only chains.
	if !isInspectionShellCommand(`{"command":"cd /tmp/fe && grep -rn \"effect_root\" node_modules/svelte/src/index-client.js 2>/dev/null; echo \"---\"; grep -rn \"effect_root\" node_modules/svelte/src/internal/index.js"}`) {
		t.Fatal("expected semicolon-chained read-only grep + echo command to count as inspection")
	}
	if !isInspectionShellCommand(`{"command":"cd /tmp/fe && sed -n '88,130p' pkg/a.go; echo \"===\"; cat pkg/b.go | head -10"}`) {
		t.Fatal("expected sed -n + echo + cat pipe chain to count as inspection")
	}
	for _, unsafe := range []string{
		`{"command":"ls -la; rm -rf tmpdir"}`,
		`{"command":"grep foo bar.go; find . -exec rm {} +"}`,
		`{"command":"echo ok; sed -i 's/a/b/' foo.go"}`,
		`{"command":"grep a b > out.txt"}`,
		`{"command":"awk 'BEGIN{system(\"id\")}' file.txt"}`,
	} {
		if isInspectionShellCommand(unsafe) {
			t.Fatalf("security boundary breached: expected isInspectionShellCommand(%s) = false", unsafe)
		}
	}

	// Non-piped semicolon chain must share a command family stem on the left query.
	c1 := `{"command":"cd /tmp/repo && grep -rn \"effect_root\" src/a.go; echo \"1\""}`
	c2 := `{"command":"cd /tmp/repo && grep -rn \"effect_root\" src/a.go; echo \"2\""}`
	if f1, f2 := commandFamilySignature("run_command", c1), commandFamilySignature("run_command", c2); f1 == "" || f1 != f2 {
		t.Fatalf("expected matching semicolon commandFamilySignature, got %q vs %q", f1, f2)
	}

	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	var llmCalls, execCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := llmCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n <= 2 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":   fmt.Sprintf("semi_%d", n),
							"type": "function",
							"function": map[string]any{
								"name":      "run_command",
								"arguments": `{"command":"grep -rn \"FindMailbox\" src/repo.go; echo \"---\"; tail -5 src/repo.go"}`,
							},
						}},
					},
				}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": "Done after semicolon dedup."},
			}},
		})
	}))
	defer srv.Close()

	r := NewRunner(eng, Config{
		Provider: "deepseek",
		BaseURL:  srv.URL,
		APIKey:   "sk-test",
		Model:    "deepseek-chat",
		Out:      &bytes.Buffer{},
	})
	r.execTool = func(tc toolCall) string {
		execCount.Add(1)
		return strings.Repeat("src/repo.go:10: FindMailboxByID\n", 15)
	}

	reply, err := r.Run(context.Background(), "Inspect FindMailbox")
	if err != nil || reply != "Done after semicolon dedup." {
		t.Fatalf("Run = (%q, %v), want clean completion", reply, err)
	}
	if execCount.Load() != 1 {
		t.Fatalf("expected 2nd semicolon inspection call to dedup-skip, executed %d times", execCount.Load())
	}

	traces, err := eng.ListStepTraces(r.ThreadID(), "", 10)
	if err != nil || len(traces) < 2 {
		t.Fatalf("ListStepTraces = (%d, %v), want >=2", len(traces), err)
	}
	var sawDedup, sawReadOnly, sawEventSeq bool
	for _, tr := range traces {
		if tr.EventSeq > 0 {
			sawEventSeq = true
		}
		if tr.IsReadOnly {
			sawReadOnly = true
		}
		if tr.WasDedupSkip && tr.SavedTokensEst > 0 {
			sawDedup = true
		}
	}
	if !sawEventSeq || !sawReadOnly || !sawDedup {
		t.Fatalf("expected event_seq>0 (%v), is_readonly (%v), and dedup saved tokens (%v) across traces: %+v",
			sawEventSeq, sawReadOnly, sawDedup, traces)
	}
}

func TestVendorInspectionLoopTriggersEarlySynthesis(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	var step atomic.Int32
	var sawVendorWarn, sawSynth atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := step.Add(1)
		var body struct {
			Tools    []any         `json:"tools"`
			Messages []chatMessage `json:"messages"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		for _, m := range body.Messages {
			if m.Role == "tool" && strings.Contains(m.Content, "third-party dependencies (node_modules)") {
				sawVendorWarn.Store(true)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if len(body.Tools) == 0 {
			sawSynth.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{"role": "assistant", "content": "Stopped digging into node_modules and synthesized findings."},
				}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"id":   fmt.Sprintf("nm_%d", n),
						"type": "function",
						"function": map[string]any{
							"name":      "run_command",
							"arguments": fmt.Sprintf(`{"command":"cd /tmp/fe && grep -rn \"sym_%d\" node_modules/svelte/src/file_%d.js; echo \"---\""}`, n, n),
						},
					}},
				},
			}},
		})
	}))
	defer srv.Close()

	r := NewRunner(eng, Config{
		Provider: "deepseek",
		BaseURL:  srv.URL,
		APIKey:   "sk-test",
		Model:    "deepseek-chat",
		Out:      &bytes.Buffer{},
	})
	r.execTool = func(tc toolCall) string {
		return "match " + tc.Function.Arguments
	}

	ans, err := r.Run(context.Background(), "Fix Svelte composables")
	if err != nil {
		t.Fatalf("expected early vendor_spin synthesis without error, got: %v", err)
	}
	if !strings.Contains(ans, "Stopped digging into node_modules") {
		t.Fatalf("unexpected reply: %q", ans)
	}
	if !sawVendorWarn.Load() || !sawSynth.Load() {
		t.Fatalf("expected vendor warning (%v) and forced synthesis (%v)", sawVendorWarn.Load(), sawSynth.Load())
	}
	if gotSteps := step.Load(); gotSteps > defaultVendorInspectStuckLimit+2 {
		t.Fatalf("expected vendor loop to cap by ~%d steps, ran %d steps", defaultVendorInspectStuckLimit, gotSteps)
	}
}

func TestStuckPausePersistsVisiblePausedEventWithoutPollutingLLMRestore(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"id":   "repeat_mut",
						"type": "function",
						"function": map[string]any{
							"name":      "run_command",
							"arguments": `{"command":"npm run build"}`,
						},
					}},
				},
			}},
		})
	}))
	defer srv.Close()

	r := NewRunner(eng, Config{
		Provider: "deepseek",
		BaseURL:  srv.URL,
		APIKey:   "sk-test",
		Model:    "deepseek-chat",
		Out:      &bytes.Buffer{},
	})
	r.execTool = func(tc toolCall) string {
		return "exit error: exit status 2"
	}

	_, err = r.Run(context.Background(), "Build project")
	var se *StuckError
	if !errors.As(err, &se) {
		t.Fatalf("expected StuckError pause, got: %v", err)
	}

	tid := r.ThreadID()
	evs, err := eng.ListThreadEvents(tid, 50)
	if err != nil {
		t.Fatalf("ListThreadEvents: %v", err)
	}
	var sawPausedVisible bool
	for _, ev := range evs {
		if ev.Role == "paused" && ev.Visibility == "visible" && ev.Channel == "chat" {
			sawPausedVisible = true
		}
	}
	if !sawPausedVisible {
		t.Fatalf("expected visible paused event persisted in conversation_events, got: %+v", evs)
	}

	// Reloading the thread into a fresh Runner must NOT inject the paused UI card into LLM history.
	r2 := NewRunner(eng, Config{Out: &bytes.Buffer{}})
	if err := r2.LoadThread(tid); err != nil {
		t.Fatalf("LoadThread: %v", err)
	}
	r2.mu.RLock()
	restored := append([]chatMessage(nil), r2.history...)
	r2.mu.RUnlock()
	for _, m := range restored {
		if strings.Contains(m.Content, "Tether menjeda loop") || m.Role == "paused" {
			t.Fatalf("paused UI event leaked into LLM restored history: %+v", m)
		}
	}
}

func TestShellGrepSpinCapsDistinctWorkspaceGreps(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	var step atomic.Int32
	var sawSynth atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := step.Add(1)
		var body struct {
			Tools []any `json:"tools"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if len(body.Tools) == 0 {
			sawSynth.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{"role": "assistant", "content": "Shell grep spin synthesized cleanly."},
				}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"id":   fmt.Sprintf("sg_%d", n),
						"type": "function",
						"function": map[string]any{
							"name":      "run_command",
							"arguments": fmt.Sprintf(`{"command":"grep -rn \"pattern_%d\" src/mod_%d.go; echo \"ok\""}`, n, n),
						},
					}},
				},
			}},
		})
	}))
	defer srv.Close()

	r := NewRunner(eng, Config{
		Provider: "deepseek",
		BaseURL:  srv.URL,
		APIKey:   "sk-test",
		Model:    "deepseek-chat",
		Out:      &bytes.Buffer{},
	})
	r.execTool = func(tc toolCall) string {
		return "src/mod.go:1: match " + tc.Function.Arguments
	}

	ans, err := r.Run(context.Background(), "Inspect everything via shell")
	if err != nil {
		t.Fatalf("expected shell_grep_spin to synthesize cleanly, got err: %v", err)
	}
	if !sawSynth.Load() || ans != "Shell grep spin synthesized cleanly." {
		t.Fatalf("expected synthesis, got synth=%v ans=%q", sawSynth.Load(), ans)
	}
	if got := step.Load(); got > defaultShellGrepStuckLimit+2 {
		t.Fatalf("expected shell grep spin to stop around %d steps, got %d", defaultShellGrepStuckLimit, got)
	}
}
