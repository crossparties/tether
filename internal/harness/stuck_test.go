package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
