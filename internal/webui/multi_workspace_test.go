package webui

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crossparties/tether/internal/core"
	"github.com/crossparties/tether/internal/harness"
)

type capturedSSE struct {
	event string
	data  string
}

func openScopedSSE(t *testing.T, cli *testWebClient, wsID string) (<-chan capturedSSE, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cli.base+"/api/v1/events?workspace="+wsID, nil)
	if err != nil {
		t.Fatalf("new SSE req: %v", err)
	}
	if cli.cookie != nil {
		req.AddCookie(cli.cookie)
	}
	resp, err := cli.client.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("SSE connect failed: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		t.Fatalf("SSE status = %d", resp.StatusCode)
	}

	out := make(chan capturedSSE, 128)
	go func() {
		defer close(out)
		defer resp.Body.Close()
		scanner := bufio.NewScanner(resp.Body)
		var curEvent, curData string
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				curEvent = strings.TrimSpace(strings.TrimPrefix(line, "event: "))
			case strings.HasPrefix(line, "data: "):
				curData = strings.TrimPrefix(line, "data: ")
			case line == "":
				if curEvent != "" {
					out <- capturedSSE{event: curEvent, data: curData}
				}
				curEvent, curData = "", ""
			}
		}
	}()
	return out, cancel
}

func TestMultiWorkspaceParallelTurnsScopedSSEAndApprovalIsolation(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())

	dirA := t.TempDir()
	dirB := t.TempDir()
	if err := os.WriteFile(filepath.Join(dirA, "alpha.txt"), []byte("hello from alpha"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirB, "beta.txt"), []byte("hello from beta"), 0644); err != nil {
		t.Fatal(err)
	}

	// Shared mock AI server handling 1 API key across both Folder A and Folder B simultaneously.
	// Folder A streams slowly; Folder B invokes a guarded write_file to trigger an approval gate.
	var activeConcurrent, peakConcurrent atomic.Int32
	var bStep atomic.Int32
	mockAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := activeConcurrent.Add(1)
		for {
			p := peakConcurrent.Load()
			if cur <= p || peakConcurrent.CompareAndSwap(p, cur) {
				break
			}
		}
		defer activeConcurrent.Add(-1)

		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		rawBytes, _ := json.Marshal(payload)
		rawStr := string(rawBytes)

		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		if strings.Contains(rawStr, "TASK_FOR_ALPHA") {
			// Hold stream slightly so Folder A & B overlap concurrently.
			time.Sleep(120 * time.Millisecond)
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"alpha-reply\"},\"finish_reason\":\"stop\"}]}\n\n")
			flusher.Flush()
			fmt.Fprint(w, "data: [DONE]\n\n")
			flusher.Flush()
			return
		}

		if strings.Contains(rawStr, "TASK_FOR_BETA") {
			step := bStep.Add(1)
			if step == 1 {
				// Trigger guarded write_file approval on beta.txt
				chunk := map[string]any{
					"choices": []map[string]any{{
						"finish_reason": "tool_calls",
						"delta": map[string]any{
							"tool_calls": []map[string]any{{
								"index": 0,
								"id":    "call_beta_write",
								"type":  "function",
								"function": map[string]any{
									"name":      "write_file",
									"arguments": `{"path":"beta.txt","content":"updated-by-beta"}`,
								},
							}},
						},
					}},
				}
				b, _ := json.Marshal(chunk)
				fmt.Fprintf(w, "data: %s\n\n", b)
				flusher.Flush()
				fmt.Fprint(w, "data: [DONE]\n\n")
				flusher.Flush()
				return
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"beta-done\"},\"finish_reason\":\"stop\"}]}\n\n")
			flusher.Flush()
			fmt.Fprint(w, "data: [DONE]\n\n")
			flusher.Flush()
			return
		}

		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer mockAI.Close()

	engA, err := core.NewEngine(dirA)
	if err != nil {
		t.Fatal(err)
	}
	defer engA.Close()

	srv, err := NewServer(Config{
		Engine:            engA,
		MaxWarmWorkspaces: 4,
		MaxInFlightPerKey: 2,
		RunnerConfig: harness.Config{
			Provider: "deepseek",
			BaseURL:  mockAI.URL,
			APIKey:   "sk-single-shared-key",
			Model:    "deepseek-chat",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer func() {
		_ = srv.Shutdown(context.Background())
		ts.Close()
	}()

	httpCli := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	cli := &testWebClient{t: t, base: ts.URL, client: httpCli}
	cli.redeemBootstrap(srv.BootstrapToken())

	// 1. Identify Folder A workspace ID
	respA := cli.do(http.MethodGet, "/api/v1/project", nil, nil)
	var projA map[string]any
	_ = json.NewDecoder(respA.Body).Decode(&projA)
	respA.Body.Close()
	wsA, _ := projA["workspace_id"].(string)
	if wsA == "" {
		t.Fatalf("expected workspace_id for Folder A, got %+v", projA)
	}

	// 2. Open Folder B in the multi-workspace pool without closing Folder A
	respOpenB := cli.do(http.MethodPost, "/api/v1/workspaces/open", map[string]any{
		"path": dirB,
		"init": true,
	}, nil)
	if respOpenB.StatusCode != http.StatusOK {
		t.Fatalf("open Folder B status = %d", respOpenB.StatusCode)
	}
	var openB map[string]any
	_ = json.NewDecoder(respOpenB.Body).Decode(&openB)
	respOpenB.Body.Close()
	wsB, _ := openB["workspace_id"].(string)
	if wsB == "" || wsB == wsA {
		t.Fatalf("expected distinct workspace_id for Folder B, got A=%q B=%q", wsA, wsB)
	}

	// Mark beta.txt as guarded in Folder B so write_file requires user approval
	respGuard := cli.do(http.MethodPatch, "/api/v1/mounts/mode", map[string]any{
		"path":        "beta.txt",
		"access_mode": "guarded",
	}, map[string]string{"X-Tether-Workspace": wsB})
	if respGuard.StatusCode != http.StatusOK {
		t.Fatalf("guard beta.txt status = %d", respGuard.StatusCode)
	}
	respGuard.Body.Close()

	// Verify strict file isolation + 404 on unknown workspace ID
	respFileA := cli.do(http.MethodGet, "/api/v1/files/content?path=alpha.txt", nil, map[string]string{"X-Tether-Workspace": wsA})
	if respFileA.StatusCode != http.StatusOK {
		t.Fatalf("expected alpha.txt readable in wsA, got %d", respFileA.StatusCode)
	}
	respFileA.Body.Close()

	respCross := cli.do(http.MethodGet, "/api/v1/files/content?path=beta.txt", nil, map[string]string{"X-Tether-Workspace": wsA})
	if respCross.StatusCode == http.StatusOK {
		t.Fatalf("wsA must NOT read Folder B's beta.txt")
	}
	respCross.Body.Close()

	respUnknown := cli.do(http.MethodGet, "/api/v1/project", nil, map[string]string{"X-Tether-Workspace": "ws-nonexistent"})
	if respUnknown.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown workspace header must return 404, got %d", respUnknown.StatusCode)
	}
	respUnknown.Body.Close()

	// 3. Subscribe two scoped SSE streams (Tab A and Tab B)
	sseA, cancelA := openScopedSSE(t, cli, wsA)
	defer cancelA()
	sseB, cancelB := openScopedSSE(t, cli, wsB)
	defer cancelB()

	// Drain initial connected frames
	<-sseA
	<-sseB

	// 4. Send parallel turns to Folder A and Folder B simultaneously
	sendA := cli.do(http.MethodPost, "/api/v1/chat/send", map[string]any{"prompt": "TASK_FOR_ALPHA"}, map[string]string{"X-Tether-Workspace": wsA})
	if sendA.StatusCode != http.StatusAccepted {
		t.Fatalf("send Folder A status = %d", sendA.StatusCode)
	}
	sendA.Body.Close()

	sendB := cli.do(http.MethodPost, "/api/v1/chat/send", map[string]any{"prompt": "TASK_FOR_BETA"}, map[string]string{"X-Tether-Workspace": wsB})
	if sendB.StatusCode != http.StatusAccepted {
		t.Fatalf("send Folder B status = %d (must run in parallel with A)", sendB.StatusCode)
	}
	sendB.Body.Close()

	// 5. Wait for approval.required on wsB AND chat.done on wsA in parallel
	var approvalID string
	var doneA, doneB bool
	var mu sync.Mutex
	var leakedToA, leakedToB []string

	deadline := time.After(8 * time.Second)
	for !(doneA && doneB) {
		select {
		case ev := <-sseA:
			if ev.event == "approval.required" || strings.Contains(ev.data, `"workspace_id":"`+wsB+`"`) || strings.Contains(ev.data, "beta-done") {
				mu.Lock()
				leakedToA = append(leakedToA, ev.event+":"+ev.data)
				mu.Unlock()
			}
			if ev.event == "chat.done" {
				doneA = true
			}
		case ev := <-sseB:
			if strings.Contains(ev.data, `"workspace_id":"`+wsA+`"`) || strings.Contains(ev.data, "alpha-reply") {
				mu.Lock()
				leakedToB = append(leakedToB, ev.event+":"+ev.data)
				mu.Unlock()
			}
			if ev.event == "approval.required" {
				var apr map[string]any
				_ = json.Unmarshal([]byte(ev.data), &apr)
				approvalID, _ = apr["id"].(string)
				if apr["workspace_id"] != wsB {
					t.Fatalf("expected approval workspace_id=%q, got %+v", wsB, apr["workspace_id"])
				}
				// Security check: Folder A MUST NOT be able to approve Folder B's approval ID!
				badApr := cli.do(http.MethodPost, "/api/v1/chat/approval", map[string]any{
					"id":      approvalID,
					"verdict": "once",
				}, map[string]string{"X-Tether-Workspace": wsA})
				if badApr.StatusCode != http.StatusNotFound {
					t.Fatalf("cross-workspace approval from wsA must return 404, got %d", badApr.StatusCode)
				}
				badApr.Body.Close()

				// Legitimate approval from Folder B succeeds
				okApr := cli.do(http.MethodPost, "/api/v1/chat/approval", map[string]any{
					"id":      approvalID,
					"verdict": "once",
				}, map[string]string{"X-Tether-Workspace": wsB})
				if okApr.StatusCode != http.StatusOK {
					t.Fatalf("approval from wsB failed with %d", okApr.StatusCode)
				}
				okApr.Body.Close()
			}
			if ev.event == "chat.done" {
				doneB = true
			}
		case <-deadline:
			t.Fatalf("timeout waiting for parallel turns: doneA=%v doneB=%v approvalID=%q", doneA, doneB, approvalID)
		}
	}

	if approvalID == "" {
		t.Fatalf("expected Folder B approval flow to trigger")
	}
	if len(leakedToA) > 0 {
		t.Fatalf("SSE leaked Folder B events to Folder A: %v", leakedToA)
	}
	if len(leakedToB) > 0 {
		t.Fatalf("SSE leaked Folder A events to Folder B: %v", leakedToB)
	}
	if peakConcurrent.Load() < 2 {
		t.Fatalf("expected parallel execution across Folder A & B (peakConcurrent >= 2), got %d", peakConcurrent.Load())
	}
}

func TestMultiWorkspaceLRUEvictionBusyGuardAndNonDestructiveProjectOpen(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())

	dirA := t.TempDir()
	dirB := t.TempDir()
	dirC := t.TempDir()
	dirD := t.TempDir()

	blockCh := make(chan struct{})
	var closeBlockOnce sync.Once
	unblock := func() { closeBlockOnce.Do(func() { close(blockCh) }) }
	defer unblock()

	mockAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-blockCh:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "done"}},
			},
		})
	}))
	defer mockAI.Close()

	engA, err := core.NewEngine(dirA)
	if err != nil {
		t.Fatal(err)
	}
	defer engA.Close()

	srv, err := NewServer(Config{
		Engine:            engA,
		MaxWarmWorkspaces: 2,
		MaxInFlightPerKey: 4,
		RunnerConfig: harness.Config{
			Provider: "deepseek",
			BaseURL:  mockAI.URL,
			APIKey:   "sk-lru-test",
			Model:    "deepseek-chat",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer func() {
		unblock()
		_ = srv.Shutdown(context.Background())
		ts.Close()
	}()

	httpCli := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	cli := &testWebClient{t: t, base: ts.URL, client: httpCli}
	cli.redeemBootstrap(srv.BootstrapToken())

	// 1. Open Folder B via legacy POST /api/v1/project/open -> Folder A stays warm!
	respB := cli.do(http.MethodPost, "/api/v1/project/open", map[string]any{"path": dirB}, nil)
	if respB.StatusCode != http.StatusOK {
		t.Fatalf("project/open B status = %d", respB.StatusCode)
	}
	var projB map[string]any
	_ = json.NewDecoder(respB.Body).Decode(&projB)
	respB.Body.Close()
	wsB, _ := projB["workspace_id"].(string)

	// Touch B so A is oldest LRU, then open C -> A is evicted cleanly (pool remains 2: B & C)
	time.Sleep(15 * time.Millisecond)
	respTouchB := cli.do(http.MethodGet, "/api/v1/project", nil, map[string]string{"X-Tether-Workspace": wsB})
	respTouchB.Body.Close()

	respC := cli.do(http.MethodPost, "/api/v1/workspaces/open", map[string]any{"path": dirC}, nil)
	if respC.StatusCode != http.StatusOK {
		t.Fatalf("workspaces/open C status = %d", respC.StatusCode)
	}
	var openC map[string]any
	_ = json.NewDecoder(respC.Body).Decode(&openC)
	respC.Body.Close()
	wsC, _ := openC["workspace_id"].(string)

	respList := cli.do(http.MethodGet, "/api/v1/workspaces", nil, nil)
	var listRes struct {
		Workspaces []map[string]any `json:"workspaces"`
	}
	_ = json.NewDecoder(respList.Body).Decode(&listRes)
	respList.Body.Close()
	if len(listRes.Workspaces) != 2 {
		t.Fatalf("expected LRU pool cap 2 after opening C, got %d", len(listRes.Workspaces))
	}

	// 2. Make BOTH B and C busy with active turns, then try opening D -> MUST return 409 Conflict!
	sendB := cli.do(http.MethodPost, "/api/v1/chat/send", map[string]any{"prompt": "work B"}, map[string]string{"X-Tether-Workspace": wsB})
	if sendB.StatusCode != http.StatusAccepted {
		t.Fatalf("send B status = %d", sendB.StatusCode)
	}
	sendB.Body.Close()

	sendC := cli.do(http.MethodPost, "/api/v1/chat/send", map[string]any{"prompt": "work C"}, map[string]string{"X-Tether-Workspace": wsC})
	if sendC.StatusCode != http.StatusAccepted {
		t.Fatalf("send C status = %d", sendC.StatusCode)
	}
	sendC.Body.Close()

	respD := cli.do(http.MethodPost, "/api/v1/workspaces/open", map[string]any{"path": dirD}, nil)
	if respD.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when all warm slots are busy, got %d", respD.StatusCode)
	}
	respD.Body.Close()

	// Undo while turn is active on C must be rejected with 409 Conflict (C4 guard)
	undoBusy := cli.do(http.MethodPost, "/api/v1/diffs/undo-turn", map[string]any{"turn": 1}, map[string]string{"X-Tether-Workspace": wsC})
	if undoBusy.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on undo-turn during active turn, got %d", undoBusy.StatusCode)
	}
	undoBusy.Body.Close()

	// DELETE busy slot without force=true must return 409 Conflict
	delBusy := cli.do(http.MethodDelete, "/api/v1/workspaces/"+wsC, nil, nil)
	if delBusy.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 when closing busy slot without force=true, got %d", delBusy.StatusCode)
	}
	delBusy.Body.Close()

	// Unblock turns, wait briefly, then verify clean close of C
	unblock()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r := cli.do(http.MethodGet, "/api/v1/project", nil, map[string]string{"X-Tether-Workspace": wsC})
		var p map[string]any
		_ = json.NewDecoder(r.Body).Decode(&p)
		r.Body.Close()
		if active, _ := p["turn_active"].(bool); !active {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	delOK := cli.do(http.MethodDelete, "/api/v1/workspaces/"+wsC, nil, nil)
	if delOK.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 when closing idle slot C, got %d", delOK.StatusCode)
	}
	delOK.Body.Close()
}

func TestWebUIChatPausedAndActivePromptTurnActivity(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())

	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "sample.txt"), []byte("hello world\n"), 0644)

	var step atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := step.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"id":   fmt.Sprintf("call_loop_%d", n),
						"type": "function",
						"function": map[string]any{
							"name":      "read_file",
							"arguments": `{"path":"sample.txt"}`,
						},
					}},
				},
			}},
		})
	}))
	defer mockLLM.Close()

	eng, err := core.NewEngine(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	srv, err := NewServer(Config{
		Engine: eng,
		RunnerConfig: harness.Config{
			Provider: "deepseek",
			BaseURL:  mockLLM.URL,
			Model:    "deepseek-chat",
			APIKey:   "sk-loop",
		},
		Version: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer func() {
		_ = srv.Shutdown(context.Background())
		ts.Close()
	}()
	httpCli := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	cli := &testWebClient{t: t, base: ts.URL, client: httpCli}
	cli.redeemBootstrap(srv.BootstrapToken())

	wsID := srv.defaultSlot().ID
	sseCh, cancelSSE := openScopedSSE(t, cli, wsID)
	defer cancelSSE()

	sendResp := cli.do(http.MethodPost, "/api/v1/chat/send", map[string]any{
		"prompt": "inspect sample.txt carefully",
	}, map[string]string{"X-Tether-Workspace": wsID})
	if sendResp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted, got %d", sendResp.StatusCode)
	}
	sendResp.Body.Close()

	var sawActivityWithPrompt bool
	var sawToolActivity bool
	var sawPaused bool
	deadline := time.After(5 * time.Second)
	for !sawPaused {
		select {
		case ev := <-sseCh:
			switch ev.event {
			case "turn.activity":
				var p map[string]any
				_ = json.Unmarshal([]byte(ev.data), &p)
				if ap, _ := p["active_prompt"].(string); strings.Contains(ap, "inspect sample.txt") {
					sawActivityWithPrompt = true
				}
				if detail, _ := p["detail"].(string); strings.Contains(detail, "Reading sample.txt") {
					sawToolActivity = true
				}
			case "chat.paused":
				var p map[string]any
				_ = json.Unmarshal([]byte(ev.data), &p)
				if p["reason"] != "stuck_detection" || p["resumable"] != true || p["tool"] != "read_file" {
					t.Fatalf("unexpected chat.paused payload: %+v", p)
				}
				sawPaused = true
			case "chat.error":
				t.Fatalf("expected chat.paused instead of chat.error, got %s", ev.data)
			}
		case <-deadline:
			t.Fatalf("timed out waiting for chat.paused (sawActivityWithPrompt=%v sawToolActivity=%v)", sawActivityWithPrompt, sawToolActivity)
		}
	}
	if !sawActivityWithPrompt {
		t.Fatalf("expected turn.activity to include active_prompt")
	}
	if !sawToolActivity {
		t.Fatalf("expected turn.activity to include human-readable tool detail 'Reading sample.txt'")
	}
}
