package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/crossparties/tether/internal/core"
	"github.com/crossparties/tether/internal/pagination"
)

func TestTelemetryPersistenceAndHydrationAcrossRestart(t *testing.T) {
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message": map[string]any{
					"role":    "assistant",
					"content": "Done persisting usage.",
				},
			}},
			"usage": map[string]any{
				"prompt_tokens":            1200,
				"completion_tokens":        180,
				"prompt_cache_hit_tokens":  900,
				"prompt_cache_miss_tokens": 300,
			},
		})
	}))
	defer srv.Close()

	var out bytes.Buffer
	r1 := NewRunner(eng, Config{
		Provider: "deepseek",
		BaseURL:  srv.URL,
		APIKey:   "sk-test",
		Model:    "deepseek-chat",
		MaxSteps: 8,
		Out:      &out,
	})

	if _, err := r1.Run(t.Context(), "check persistence"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	r1.QueueTailNotice("remember this notice across restart")
	threadID := r1.ThreadID()

	// Verify telemetry.db waterfall & anatomy recorded.
	waterfall, err := eng.ListTokenWaterfall(threadID, 10)
	if err != nil {
		t.Fatalf("ListTokenWaterfall: %v", err)
	}
	if len(waterfall) == 0 {
		t.Fatalf("expected persisted token usage waterfall rows")
	}
	if waterfall[0].CachedTokens != 900 || waterfall[0].MissTokens != 300 {
		t.Fatalf("unexpected waterfall usage: %+v", waterfall[0])
	}
	if !strings.Contains(waterfall[0].AnatomyJSON, `"sys"`) || !strings.Contains(waterfall[0].AnatomyJSON, `"tools"`) {
		t.Fatalf("expected context anatomy JSON, got: %s", waterfall[0].AnatomyJSON)
	}

	// Simulate fresh Runner restart loading the same thread.
	var out2 bytes.Buffer
	r2 := NewRunner(eng, Config{
		Provider: "deepseek",
		BaseURL:  srv.URL,
		APIKey:   "sk-test",
		Model:    "deepseek-chat",
		MaxSteps: 8,
		Out:      &out2,
	})
	if err := r2.LoadThread(threadID); err != nil {
		t.Fatalf("LoadThread: %v", err)
	}

	mainMetrics, ok := r2.usageTracker.Get("main")
	if !ok || mainMetrics.Calls == 0 || mainMetrics.CachedTokens < 900 {
		t.Fatalf("expected usageTracker hydrated from telemetry.db, got ok=%v metrics=%+v", ok, mainMetrics)
	}

	r2.mu.RLock()
	notices := append([]string(nil), r2.pendingTailNotices...)
	r2.mu.RUnlock()
	if len(notices) == 0 || !strings.Contains(notices[0], "remember this notice across restart") {
		t.Fatalf("expected pendingTailNotices hydrated from turn_runtime_state, got %v", notices)
	}
}

func TestPersistedReadDedupEpochAwareAndEditInvalidation(t *testing.T) {
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	target := filepath.Join(ws, "sample.go")
	if err := os.WriteFile(target, []byte("package sample\n\nfunc Hello() string { return \"v1\" }\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	r := NewRunner(eng, Config{Provider: "deepseek", Model: "deepseek-chat", APIKey: "sk-test", Out: &out})
	tc := toolCall{
		ID:   "call_1",
		Type: "function",
		Function: functionCall{
			Name:      "read_file",
			Arguments: `{"path":"sample.go"}`,
		},
	}

	// Initially not in telemetry.db.
	if _, _, hit := r.checkPersistedReadDedup(tc); hit {
		t.Fatalf("expected initial dedup miss")
	}

	// Record inspection in epoch 0.
	r.mu.Lock()
	r.activeStep = 1
	r.mu.Unlock()
	r.recordPersistedRead(tc)

	// Same file, same epoch -> dedup HIT!
	stub, saved, hit := r.checkPersistedReadDedup(tc)
	if !hit || !strings.Contains(stub, "unchanged") {
		t.Fatalf("expected persisted read dedup hit, got hit=%v saved=%d stub=%q", hit, saved, stub)
	}

	// Simulate condensation incrementing epoch -> dedup MUST MISS so agent can re-read lost context.
	r.mu.Lock()
	r.condenseEpoch++
	r.mu.Unlock()
	if _, _, hit := r.checkPersistedReadDedup(tc); hit {
		t.Fatalf("expected dedup miss after condenseEpoch incremented")
	}

	// Re-record in epoch 1 -> dedup HIT again.
	r.mu.Lock()
	r.activeStep = 2
	r.mu.Unlock()
	r.recordPersistedRead(tc)
	if _, _, hit := r.checkPersistedReadDedup(tc); !hit {
		t.Fatalf("expected dedup hit after recording in new epoch")
	}

	// Invalidate after edit_file -> dedup MISS.
	r.invalidatePersistedRead("sample.go")
	if _, _, hit := r.checkPersistedReadDedup(tc); hit {
		t.Fatalf("expected dedup miss after invalidatePersistedRead")
	}

	// Re-record, then mutate file content on disk -> SHA-256 mismatch -> dedup MISS.
	r.mu.Lock()
	r.activeStep = 3
	r.mu.Unlock()
	r.recordPersistedRead(tc)
	if err := os.WriteFile(target, []byte("package sample\n\nfunc Hello() string { return \"v2\" }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, hit := r.checkPersistedReadDedup(tc); hit {
		t.Fatalf("expected dedup miss when disk content SHA-256 changed")
	}
}

func TestWarmCacheSendsFrozenToolsAndHistoryPrefix(t *testing.T) {
	var sawTools int
	var sawMsgs int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Tools    []openAITool  `json:"tools"`
			Messages []chatMessage `json:"messages"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		sawTools = len(body.Tools)
		sawMsgs = len(body.Messages)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{"role": "assistant", "content": "ok"},
			}},
		})
	}))
	defer srv.Close()

	var out bytes.Buffer
	r := newTestRunner(t, &out)
	r.cfg.BaseURL = srv.URL
	r.cfg.APIKey = "sk-test"
	r.cfg.Model = "deepseek-chat"

	head, _ := r.ensureFrozenHead()
	r.mu.Lock()
	r.history = []chatMessage{
		{Role: "system", Content: head},
		{Role: "user", Content: "first turn"},
		{Role: "assistant", Content: "first answer"},
	}
	r.mu.Unlock()

	ok, err := r.WarmCache(t.Context())
	if err != nil || !ok {
		t.Fatalf("WarmCache: ok=%v err=%v", ok, err)
	}
	if sawTools == 0 {
		t.Fatalf("expected WarmCache to send frozenTools to align KV prefix, got 0 tools")
	}
	if sawMsgs < 4 {
		t.Fatalf("expected WarmCache to include frozen history prefix + ping message (>=4), got %d", sawMsgs)
	}
}

func TestSynthesizeReadOnlyFinalUsesToolChoiceNoneWithFallback(t *testing.T) {
	var attempts atomic.Int32
	var sawToolChoiceNone bool
	var sawFallbackNoTools bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := attempts.Add(1)
		var body map[string]any
		_ = json.NewDecoder(req.Body).Decode(&body)
		if tc, ok := body["tool_choice"].(string); ok && tc == "none" {
			sawToolChoiceNone = true
		}
		if _, hasTools := body["tools"]; !hasTools {
			sawFallbackNoTools = true
		}
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			// Simulate provider rejecting tool_choice:"none" with HTTP 400.
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"tool_choice none unsupported"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message": map[string]any{
					"role":    "assistant",
					"content": "Synthesized after fallback.",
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

	head, _ := r.ensureFrozenHead()
	msgs := []chatMessage{
		{Role: "system", Content: head},
		{Role: "user", Content: "analyze repo"},
	}
	ans, ok := r.synthesizeReadOnlyFinal(t.Context(), "main", msgs, &stuckTrigger{kind: "read_only_budget"}, &out, nil)
	if !ok || ans != "Synthesized after fallback." {
		t.Fatalf("expected fallback synthesis success, got ok=%v ans=%q", ok, ans)
	}
	if !sawToolChoiceNone || !sawFallbackNoTools {
		t.Fatalf("expected tool_choice=none first (%v) then fallback tools=nil (%v)", sawToolChoiceNone, sawFallbackNoTools)
	}
}

func TestBtwTelemetryIsolationPromoteAndPinPersistence(t *testing.T) {
	ws := t.TempDir()
	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	if err := os.WriteFile(filepath.Join(ws, "app.go"), []byte("package main\nfunc main() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message": map[string]any{
					"role":    "assistant",
					"content": "Use SQLite WAL + telemetry.db for observability.",
				},
			}},
			"usage": map[string]any{
				"prompt_tokens":            400,
				"completion_tokens":        50,
				"prompt_cache_hit_tokens":  200,
				"prompt_cache_miss_tokens": 200,
			},
		})
	}))
	defer srv.Close()

	var out bytes.Buffer
	r := NewRunner(eng, Config{Provider: "deepseek", BaseURL: srv.URL, APIKey: "sk-test", Model: "deepseek-chat", Out: &out})
	threadID := r.ThreadID()

	// Verify Indonesian keyword detection triggers read-only code inspection mode.
	if !looksLikeCodeInspectionQuery("tolong cek baris error di fungsi login") {
		t.Fatalf("expected Indonesian query to trigger looksLikeCodeInspectionQuery")
	}

	beforeEvents, _ := eng.ListThreadEvents(threadID, 100)
	ans, err := r.RunSideChat(t.Context(), "apa fungsi telemetry.db?")
	if err != nil {
		t.Fatalf("RunSideChat: %v", err)
	}
	if !strings.Contains(ans, "SQLite WAL") {
		t.Fatalf("unexpected /btw answer: %q", ans)
	}

	// 1. session.db conversation_events MUST remain untouched by RunSideChat.
	afterEvents, _ := eng.ListThreadEvents(threadID, 100)
	if len(afterEvents) != len(beforeEvents) {
		t.Fatalf("RunSideChat mutated session.db conversation_events: %d -> %d", len(beforeEvents), len(afterEvents))
	}

	// 2. telemetry.db MUST log usage_id="btw" isolated from main.
	aggs, err := eng.AggregateTokenUsage(threadID)
	if err != nil {
		t.Fatalf("AggregateTokenUsage: %v", err)
	}
	byID := make(map[string]core.UsageAggregate, len(aggs))
	for _, a := range aggs {
		byID[a.UsageID] = a
	}
	btwAgg, ok := byID["btw"]
	if !ok || btwAgg.Calls != 1 || btwAgg.PromptTokens != 400 {
		t.Fatalf("expected isolated btw aggregate in telemetry.db, got ok=%v agg=%+v", ok, btwAgg)
	}
	if _, mainExists := byID["main"]; mainExists {
		t.Fatalf("RunSideChat leaked usage into main usage_id")
	}

	// 3. thread_inspected_files MUST NOT be polluted by /btw.
	if inspected, _ := eng.ListInspectedFiles(threadID, 10); len(inspected) != 0 {
		t.Fatalf("RunSideChat polluted thread_inspected_files: %+v", inspected)
	}

	// 4. PromoteBtwToMain writes visibility='visible' & channel='chat'.
	if err := r.PromoteBtwToMain("apa fungsi telemetry.db?", ans); err != nil {
		t.Fatalf("PromoteBtwToMain: %v", err)
	}
	visPage, err := eng.ListThreadEventsPageWithFilter(threadID, "", "visible", pagination.CursorRequest{Limit: 20})
	if err != nil {
		t.Fatalf("ListThreadEventsPageWithFilter: %v", err)
	}
	foundPromoted := false
	for _, ev := range visPage.Items {
		if ev.Visibility == "visible" && ev.Channel == "chat" && strings.Contains(ev.PayloadJSON, "Promoted from /btw") {
			foundPromoted = true
			break
		}
	}
	if !foundPromoted {
		t.Fatalf("expected promoted /btw event with visibility=visible, channel=chat; got %+v", visPage.Items)
	}

	// 5. PinBtwAsDecision writes decision + memory_fts + persists tail notice to turn_runtime_state.
	if err := r.PinBtwAsDecision("telemetry-split", "Keep telemetry.db isolated from session.db", "prevent spam"); err != nil {
		t.Fatalf("PinBtwAsDecision: %v", err)
	}
	memHits, err := eng.SearchMemory("telemetry", 5)
	if err != nil || len(memHits) == 0 {
		t.Fatalf("expected PinBtwAsDecision to be searchable in memory_fts, err=%v hits=%+v", err, memHits)
	}
	st, stFound, err := eng.LoadTurnRuntimeState(threadID, "")
	if err != nil || !stFound || len(st.PendingNotices) == 0 {
		t.Fatalf("expected PinBtwAsDecision tail notice persisted in turn_runtime_state, found=%v err=%v st=%+v", stFound, err, st)
	}
}

func TestAutoCondenserUsesZeroLLMDeterministicPathForToolHeavySpan(t *testing.T) {
	var httpCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		httpCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	var out bytes.Buffer
	r := newTestRunner(t, &out)
	r.cfg.BaseURL = srv.URL
	r.cfg.APIKey = "sk-test"
	r.cfg.Model = "deepseek-chat"
	_ = r.engine.SetProjectSetting("condenser_mode", "auto")

	msgs := []chatMessage{
		{Role: "system", Content: "Immutable system head"},
		{Role: "user", Content: "Inspect the codebase and fix bug X"},
	}
	// Add 10 tool-heavy steps (assistant tool_call + tool output).
	for i := 0; i < 10; i++ {
		callID := fmt.Sprintf("call_%d", i)
		msgs = append(msgs,
			chatMessage{
				Role: "assistant",
				ToolCalls: []toolCall{{
					ID:   callID,
					Type: "function",
					Function: functionCall{
						Name:      "read_file",
						Arguments: fmt.Sprintf(`{"path":"pkg/file_%d.go"}`, i),
					},
				}},
			},
			chatMessage{
				Role:       "tool",
				ToolCallID: callID,
				Content:    strings.Repeat(fmt.Sprintf("line content for file_%d.go\n", i), 80),
			},
		)
	}
	msgs = append(msgs, chatMessage{Role: "user", Content: "Now summarize what we found"})

	condensed, res, err := r.condenseMessages(t.Context(), msgs, true)
	if err != nil {
		t.Fatalf("condenseMessages: %v", err)
	}
	if !res.Condensed {
		t.Fatalf("expected condensation to occur: %+v", res)
	}
	if httpCalls.Load() != 0 {
		t.Fatalf("expected 0 LLM HTTP calls for tool-heavy auto condensation, got %d", httpCalls.Load())
	}
	if len(condensed) >= len(msgs) {
		t.Fatalf("expected condensed message count (%d) < original (%d)", len(condensed), len(msgs))
	}
	if r.currentCondenseEpoch() < 1 {
		t.Fatalf("expected condenseEpoch to increment, got %d", r.currentCondenseEpoch())
	}
}

func TestDeterministicCondenserIgnoresCodeErrorWordsAndPriorSummaries(t *testing.T) {
	cleanSpan := []chatMessage{
		{Role: "user", Content: "[Episodic Condensation Summary]\n1. Goal: older task\n2. Modified Files & Line State: None\n3. Active Errors: None\n4. Rejected/Undone Changes: None\n5. Next Step: continue"},
		{Role: "user", Content: "Audit domain services"},
		{
			Role: "assistant",
			ToolCalls: []toolCall{{
				ID:       "c1",
				Function: functionCall{Name: "read_file", Arguments: `{"path":"internal/domain/service.go"}`},
			}},
		},
		{
			Role:       "tool",
			ToolCallID: "c1",
			Content:    "import { navigationApi } from '$lib/api';\n// ErrorBox component handles error states cleanly\nexport function formatError(err: Error) {}",
		},
		{Role: "assistant", Content: "Ready to summarize cleanly."},
	}
	summaryClean := buildDeterministicCondenseSummary(cleanSpan)
	if !strings.Contains(summaryClean, "1. Goal: Audit domain services") {
		t.Fatalf("expected real user goal to win over prior summary, got:\n%s", summaryClean)
	}
	if !strings.Contains(summaryClean, "3. Active Errors: None") {
		t.Fatalf("expected normal code mentioning error to NOT be recorded as Active Errors, got:\n%s", summaryClean)
	}
	if !strings.Contains(summaryClean, "4. Rejected/Undone Changes: None") {
		t.Fatalf("expected prior summary header 'Undone' not to match Rejected/Undone Changes, got:\n%s", summaryClean)
	}

	errSpan := []chatMessage{
		{Role: "user", Content: "Fix build"},
		{
			Role:       "tool",
			ToolCallID: "c2",
			Content:    "Running build...\nsrc/app.ts:4:1: error TS2304: Cannot find name 'MissingType'\n",
		},
	}
	summaryErr := buildDeterministicCondenseSummary(errSpan)
	if !strings.Contains(summaryErr, "3. Active Errors: src/app.ts:4:1: error TS2304:") {
		t.Fatalf("expected compiler error line to be extracted accurately, got:\n%s", summaryErr)
	}
}
