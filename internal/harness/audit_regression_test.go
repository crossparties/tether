package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/crossparties/tether/internal/core"
	"github.com/crossparties/tether/internal/hooks"
	"github.com/crossparties/tether/internal/safety"
)

func TestAuditRegression_LLMCannotSelfApproveViaApproveChange(t *testing.T) {
	eng, err := core.NewEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	r := NewRunner(eng, Config{Provider: "ollama", Out: &bytes.Buffer{}})
	res, isErr := r.executeGuardedToolStatus(toolCall{
		ID:   "tc-inject",
		Type: "function",
		Function: functionCall{
			Name:      "approve_change",
			Arguments: `{"path":".","scope":"all"}`,
		},
	}, &bytes.Buffer{})
	if !isErr || !strings.Contains(res, "not exposed") {
		t.Fatalf("expected approve_change from LLM to be denied, got isErr=%v res=%q", isErr, res)
	}
	grants, err := eng.ListApprovalGrants()
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 0 {
		t.Fatalf("expected zero grants after blocked approve_change, got %+v", grants)
	}
}

func TestAuditRegression_SingleCondensationRowNoCrossThreadLeakAndMeaningfulSplit(t *testing.T) {
	eng, err := core.NewEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	mock := newMockPrefixCacheServer(func(callIdx int, raw map[string]any, req capturedAPIRequest) (chatMessage, string) {
		rawMsgs, _ := json.Marshal(raw["messages"])
		if strings.Contains(string(rawMsgs), "EXACTLY these 5 numbered markdown sections") {
			return chatMessage{
				Role:    "assistant",
				Content: "1. Goal: Keep history clean\n2. Modified Files & Line State: none\n3. Active Errors: None\n4. Rejected/Undone Changes: None\n5. Next Step: Continue",
			}, "stop"
		}
		return chatMessage{Role: "assistant", Content: fmt.Sprintf("reply-%d", callIdx)}, "stop"
	})
	defer mock.Close()

	r := NewRunner(eng, Config{
		Provider:          "deepseek",
		Model:             "deepseek-chat",
		BaseURL:           mock.URL(),
		APIKey:            "sk-audit",
		ContextWindow:     2000,
		CondenseRatio:     0.72,
		CondenseMaxEvents: 6,
		Out:               &bytes.Buffer{},
	})

	for i := 1; i <= 4; i++ {
		if _, err := r.Run(context.Background(), fmt.Sprintf("Turn %d work", i)); err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
	}

	// Exactly ONE condensation row must be persisted for Turn 4's condensation.
	evs, err := eng.ListThreadEvents(r.ThreadID(), 100)
	if err != nil {
		t.Fatal(err)
	}
	condCount := 0
	for _, ev := range evs {
		if ev.Role == "condensation" {
			condCount++
		}
	}
	if condCount != 1 {
		t.Fatalf("expected exactly 1 condensation event, got %d", condCount)
	}

	// Reload into fresh runner -> exact history match with zero duplicated user turn or system head.
	r2 := NewRunner(eng, Config{Provider: "deepseek", BaseURL: mock.URL(), APIKey: "sk-audit", Out: &bytes.Buffer{}})
	if err := r2.LoadThread(r.ThreadID()); err != nil {
		t.Fatal(err)
	}
	sysCount := 0
	turn4Count := 0
	for _, m := range r2.history {
		if m.Role == "system" {
			sysCount++
		}
		if m.Role == "user" && strings.Contains(m.Content, "Turn 4 work") {
			turn4Count++
		}
	}
	if sysCount != 1 || turn4Count != 1 {
		t.Fatalf("expected 1 system and 1 Turn 4 message after LoadThread, got sys=%d turn4=%d", sysCount, turn4Count)
	}

	// /compact on Thread A followed by new Thread B must NOT write a condensation event into Thread B.
	if _, err := r.CondenseHistory(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	thB, err := eng.CreateThread("", "Thread B", "code")
	if err != nil {
		t.Fatal(err)
	}
	r.ClearHistory()
	r.SetThreadID(thB.ID)
	if _, err := r.Run(context.Background(), "fresh prompt on B"); err != nil {
		t.Fatal(err)
	}
	evsB, err := eng.ListThreadEvents(thB.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evsB {
		if ev.Role == "condensation" {
			t.Fatalf("unexpected leaked condensation event in Thread B: %+v", ev)
		}
	}

	// Long 120-message single-turn tool loop must condense a substantial span (not just 2 messages).
	longMsgs := make([]chatMessage, 0, 122)
	longMsgs = append(longMsgs,
		chatMessage{Role: "system", Content: "sys"},
		chatMessage{Role: "user", Content: "[Episodic Condensation Summary]\nold"},
		chatMessage{Role: "user", Content: "start big task"},
	)
	for i := 0; i < 59; i++ {
		id := fmt.Sprintf("c%d", i)
		longMsgs = append(longMsgs,
			chatMessage{Role: "assistant", ToolCalls: []toolCall{{ID: id, Type: "function", Function: functionCall{Name: "read_file", Arguments: `{}`}}}},
			chatMessage{Role: "tool", ToolCallID: id, Content: "ok"},
		)
	}
	split := findSafeCondenseSplit(longMsgs, 12)
	if split < 90 {
		t.Fatalf("expected findSafeCondenseSplit to condense bulk of 121-msg tool loop (>=90), got %d", split)
	}
}

func TestAuditRegression_ShellAndCatastrophicWrapperBypasses(t *testing.T) {
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	for _, cmd := range []string{
		`command sh -c 'cat .env'`,
		`timeout 5 bash -c 'cat .env'`,
		`env env sh -c 'cat .env'`,
		`nice -n 5 sh -c 'cat .env'`,
	} {
		if ok, _ := safety.CheckShellCommand(cmd, ws); ok {
			t.Errorf("expected CheckShellCommand to block wrapper bypass %q", cmd)
		}
	}

	h := hooks.NewHandler(eng)
	for _, cmd := range []string{
		`FOO1=1 rm -rf /`,
		`env rm -rf /`,
		`command rm -rf /`,
		`sh -ec "rm -rf /"`,
	} {
		inJSON, _ := json.Marshal(hooks.HookInput{ToolName: "run_command", Command: cmd})
		out, err := h.Handle("PreToolUse", strings.NewReader(string(inJSON)))
		if err != nil {
			t.Fatalf("PreToolUse %q err: %v", cmd, err)
		}
		var parsed hooks.HookOutput
		if uerr := json.Unmarshal([]byte(out), &parsed); uerr != nil || parsed.Decision != "deny" {
			t.Errorf("expected PreToolUse to deny catastrophic bypass %q, got out=%q err=%v", cmd, out, uerr)
		}
	}
}
