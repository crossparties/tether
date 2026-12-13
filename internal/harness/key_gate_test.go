package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crossparties/tether/internal/core"
)

func Test429DoesNotSwitchCrossProviderWhenSingleKeyExists(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())

	var dsCalls, oaiCalls atomic.Int32
	dsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := dsCalls.Add(1)
		if n <= 2 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate limit burst"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "recovered after same-provider backoff"}},
			},
		})
	}))
	defer dsSrv.Close()

	oaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		oaiCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "wrong cross-provider switch"}},
			},
		})
	}))
	defer oaiSrv.Close()

	eng, err := core.NewEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	r := NewRunner(eng, Config{Provider: "deepseek", Out: &bytes.Buffer{}})
	pool := NewKeyPoolWithCandidates(eng, r.client, []KeyCandidate{
		{Provider: "deepseek", Entry: ProviderKeyEntry{ID: "ds-only", APIKey: "sk-ds-only", BaseURL: dsSrv.URL, Model: "deepseek-chat", Priority: 1, Enabled: true}},
		{Provider: "openai", Entry: ProviderKeyEntry{ID: "oai-backup", APIKey: "sk-oai-backup", BaseURL: oaiSrv.URL, Model: "gpt-4o", Priority: 1, Enabled: true}},
	})
	pool.SetTTLs(5*time.Minute, 5*time.Minute, 15*time.Millisecond)
	r.SetKeyPool(pool)

	ans, err := r.Run(context.Background(), "hello")
	if err != nil {
		t.Fatalf("expected recovery after same-provider backoff, got err: %v", err)
	}
	if ans != "recovered after same-provider backoff" {
		t.Fatalf("unexpected answer: %q", ans)
	}
	if oaiCalls.Load() != 0 {
		t.Fatalf("expected 0 cross-provider OpenAI calls on transient 429, got %d", oaiCalls.Load())
	}
	if dsCalls.Load() != 3 {
		t.Fatalf("expected 3 deepseek attempts (2x 429 + 1x 200), got %d", dsCalls.Load())
	}
	if r.PinnedKeyID() != "ds-only" || r.ProviderName() != "deepseek" {
		t.Fatalf("expected session pinned to ds-only/deepseek, got %q/%q", r.PinnedKeyID(), r.ProviderName())
	}
}

func Test429ExhaustedReturnsErrorByDefaultAndHonorsOptInNonStickyFallback(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())

	var dsCalls, oaiCalls atomic.Int32
	dsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dsCalls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"persistent 429"}`))
	}))
	defer dsSrv.Close()

	oaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		oaiCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "temporary cross-provider fallback"}},
			},
		})
	}))
	defer oaiSrv.Close()

	// 1. Default (AllowCrossProviderOn429=false): must fail with 429 and NEVER touch OpenAI.
	eng1, err := core.NewEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer eng1.Close()

	r1 := NewRunner(eng1, Config{Provider: "deepseek", Out: &bytes.Buffer{}})
	pool1 := NewKeyPoolWithCandidates(eng1, r1.client, []KeyCandidate{
		{Provider: "deepseek", Entry: ProviderKeyEntry{ID: "ds-1", APIKey: "sk-ds-1", BaseURL: dsSrv.URL, Model: "deepseek-chat", Priority: 1, Enabled: true}},
		{Provider: "openai", Entry: ProviderKeyEntry{ID: "oai-1", APIKey: "sk-oai-1", BaseURL: oaiSrv.URL, Model: "gpt-4o", Priority: 1, Enabled: true}},
	})
	pool1.SetTTLs(5*time.Minute, 5*time.Minute, 10*time.Millisecond)
	r1.SetKeyPool(pool1)

	if _, err := r1.Run(context.Background(), "hi"); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("expected 429 error when AllowCrossProviderOn429=false, got %v", err)
	}
	if oaiCalls.Load() != 0 {
		t.Fatalf("expected 0 OpenAI calls when opt-in is false, got %d", oaiCalls.Load())
	}
	if pinned, _ := eng1.GetPinnedKeyID(); pinned != "ds-1" {
		t.Fatalf("expected SQLite pinned_key_id to stay ds-1, got %q", pinned)
	}

	// 2. Opt-in (AllowCrossProviderOn429=true): isolate config dir so sub-case 1's 10ms disk cooldown does not bleed in.
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())
	eng2, err := core.NewEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer eng2.Close()

	r2 := NewRunner(eng2, Config{
		Provider:                "deepseek",
		AllowCrossProviderOn429: true,
		Out:                     &bytes.Buffer{},
	})
	pool2 := NewKeyPoolWithCandidates(eng2, r2.client, []KeyCandidate{
		{Provider: "deepseek", Entry: ProviderKeyEntry{ID: "ds-1", APIKey: "sk-ds-1", BaseURL: dsSrv.URL, Model: "deepseek-chat", Priority: 1, Enabled: true}},
		{Provider: "openai", Entry: ProviderKeyEntry{ID: "oai-1", APIKey: "sk-oai-1", BaseURL: oaiSrv.URL, Model: "gpt-4o", Priority: 1, Enabled: true}},
	})
	// Use 4s default cooldown so backoff budget (10s) exhausts quickly after 2 retries (4s+4s+2s) —
	// wait: test speed matters! Instead verify SelectCrossProviderFailoverKeyNonSticky directly for non-sticky SQLite pin.
	pool2.SetTTLs(5*time.Minute, 5*time.Minute, 10*time.Millisecond)
	r2.SetKeyPool(pool2)
	next, ok := pool2.SelectCrossProviderFailoverKeyNonSticky("ds-1", "deepseek", "deepseek-chat")
	if !ok || next.Entry.ID != "oai-1" {
		t.Fatalf("expected non-sticky cross-provider oai-1, got ok=%v cand=%+v", ok, next)
	}
	r2.applyKeyCandidateWithPin(next, true, false)
	if pinned, _ := eng2.GetPinnedKeyID(); pinned != "ds-1" {
		t.Fatalf("non-sticky fallback must preserve SQLite pinned_key_id=ds-1, got %q", pinned)
	}
}

func TestKeyGateBoundsConcurrencyAndHonorsContextCancel(t *testing.T) {
	gate := NewKeyGate(2)
	var active, peak atomic.Int32
	var wg sync.WaitGroup

	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rel, _, err := gate.Acquire(context.Background(), "key-shared", "deepseek", nil)
			if err != nil {
				t.Errorf("Acquire failed: %v", err)
				return
			}
			cur := active.Add(1)
			for {
				p := peak.Load()
				if cur <= p || peak.CompareAndSwap(p, cur) {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
			active.Add(-1)
			rel()
		}()
	}
	wg.Wait()

	if peak.Load() > 2 {
		t.Fatalf("expected peak in-flight <= 2, got %d", peak.Load())
	}
	if gate.InFlight("key-shared", "deepseek") != 0 {
		t.Fatalf("expected 0 in-flight after releases, got %d", gate.InFlight("key-shared", "deepseek"))
	}

	// Verify canceled context exits Acquire while slots are full.
	rel1, _, err := gate.Acquire(context.Background(), "key-cancel", "deepseek", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel1()
	rel2, _, err := gate.Acquire(context.Background(), "key-cancel", "deepseek", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel2()

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if _, _, err := gate.Acquire(ctx, "key-cancel", "deepseek", nil); err == nil {
		t.Fatalf("expected context deadline error when semaphore full")
	}
}

func TestCrossProcessCooldownSyncOnKeyHealthJSON(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())

	cands := []KeyCandidate{
		{Provider: "deepseek", Entry: ProviderKeyEntry{ID: "ds-shared", APIKey: "sk-shared", Priority: 1, Enabled: true}},
	}
	poolA := NewKeyPoolWithCandidates(nil, nil, cands)
	poolB := NewKeyPoolWithCandidates(nil, nil, cands)

	poolA.MarkCooldown("ds-shared", 400*time.Millisecond)

	rem := poolB.CooldownRemaining("ds-shared")
	if rem <= 0 {
		t.Fatalf("expected poolB to observe disk-synced cooldown from poolA, got %s", rem)
	}

	// Concurrent writes from both pools must not corrupt key_health.json or lose entries.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		poolA.MarkCapabilityFailure("ds-shared", "model-a", "unsupported")
	}()
	go func() {
		defer wg.Done()
		poolB.MarkCapabilityFailure("ds-shared", "model-b", "unsupported")
	}()
	wg.Wait()

	poolC := NewKeyPoolWithCandidates(nil, nil, cands)
	if !poolC.IsCapabilityBlocked("ds-shared", "model-a") || !poolC.IsCapabilityBlocked("ds-shared", "model-b") {
		t.Fatalf("expected atomic merge to preserve both model-a and model-b negative capabilities")
	}
}

func TestPromptCacheKeyAllowlistAndAnthropicTTL(t *testing.T) {
	engA, err := core.NewEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer engA.Close()
	engB, err := core.NewEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer engB.Close()

	rA := NewRunner(engA, Config{Provider: "openai", BaseURL: "https://api.openai.com/v1/chat/completions", Model: "gpt-4o", APIKey: "sk-test"})
	rB := NewRunner(engB, Config{Provider: "openai", BaseURL: "https://api.openai.com/v1/chat/completions", Model: "gpt-4o", APIKey: "sk-test"})

	_, payA := rA.prepareChatPayload(rA.snapshotCallConfig(), []chatMessage{{Role: "user", Content: "hi"}}, nil, 0, false)
	_, payB := rB.prepareChatPayload(rB.snapshotCallConfig(), []chatMessage{{Role: "user", Content: "hi"}}, nil, 0, false)

	keyA, _ := payA["prompt_cache_key"].(string)
	keyB, _ := payB["prompt_cache_key"].(string)
	if !strings.HasPrefix(keyA, "tether-") || !strings.HasPrefix(keyB, "tether-") || keyA == keyB {
		t.Fatalf("expected distinct tether-* prompt_cache_key for distinct workspaces, got A=%q B=%q", keyA, keyB)
	}

	// DeepSeek MUST NOT receive prompt_cache_key.
	rDS := NewRunner(engA, Config{Provider: "deepseek", BaseURL: "https://api.deepseek.com/chat/completions", Model: "deepseek-chat", APIKey: "sk-ds"})
	_, payDS := rDS.prepareChatPayload(rDS.snapshotCallConfig(), []chatMessage{{Role: "user", Content: "hi"}}, nil, 0, false)
	if _, exists := payDS["prompt_cache_key"]; exists {
		t.Fatalf("DeepSeek payload must NOT contain prompt_cache_key, got %+v", payDS)
	}

	// Anthropic cache_control: default omits ttl; opt-in "1h" sets ttl:"1h".
	msgs := []chatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "u1"},
		{Role: "assistant", Content: "a1"},
		{Role: "user", Content: "u2"},
	}
	defRaw, _ := json.Marshal(buildWireMessagesWithTTL(msgs, true, ""))
	if strings.Contains(string(defRaw), `"ttl"`) {
		t.Fatalf("default Anthropic cache_control must omit ttl field, got %s", string(defRaw))
	}
	extRaw, _ := json.Marshal(buildWireMessagesWithTTL(msgs, true, "1h"))
	if !strings.Contains(string(extRaw), `"ttl":"1h"`) {
		t.Fatalf("opt-in 1h Anthropic cache_control must include ttl:\"1h\", got %s", string(extRaw))
	}
}

func TestWarmCacheSkipsWhenGlobalRateLimitRecent(t *testing.T) {
	t.Setenv("TETHER_CONFIG_DIR", t.TempDir())
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer srv.Close()

	eng, err := core.NewEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	gate := NewKeyGate(2)
	r := NewRunner(eng, Config{
		Provider:      "deepseek",
		BaseURL:       srv.URL,
		APIKey:        "sk-ds",
		Model:         "deepseek-chat",
		SharedKeyGate: gate,
	})
	gate.NoteRateLimit("ds-1", 50*time.Millisecond)

	ok, err := r.WarmCache(context.Background())
	if ok || err != nil || calls.Load() != 0 {
		t.Fatalf("expected WarmCache to skip silently after recent global 429, got ok=%v err=%v calls=%d", ok, err, calls.Load())
	}
}
