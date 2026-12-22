package harness

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crossparties/tether/internal/core"
	"github.com/crossparties/tether/internal/hooks"
	"github.com/crossparties/tether/internal/mcp"
	"github.com/crossparties/tether/internal/snapshot"
	"github.com/crossparties/tether/internal/ui"
)

const (
	defaultMaxParallelReadTools = 4
	defaultMaxLengthContinue    = 2
	defaultStuckRepeatLimit     = 3
	defaultWarmCacheInterval    = 295 * time.Second
	defaultWarmCacheMaxPings    = 4
	defaultWarmCacheIdleMax     = 10 * time.Minute
)

// Config holds Universal API Harness settings
type Config struct {
	Version                 string
	Runtime                 string // web | tui | repl | cli
	Provider                string
	BaseURL                 string
	APIKey                  string
	Model                   string
	MaxSteps                int
	ContextWindow           int
	CondenseRatio           float64
	CondenseMaxEvents       int
	Out                     io.Writer
	StreamIdleTimeout       time.Duration
	WarmCacheInterval       time.Duration
	WarmCacheMaxPings       int
	WarmCacheIdleMax        time.Duration
	ExternalMCP             *mcp.ClientManager
	AllowCrossProviderOn429 bool
	MaxInFlightPerKey       int
	AnthropicCacheTTL       string
	SharedKeyGate           *KeyGate
	SharedKeyPool           *KeyPool
}

type callSnapshot struct {
	provider                string
	baseURL                 string
	apiKey                  string
	model                   string
	pinnedKeyID             string
	idleTimeout             time.Duration
	anthropicCacheTTL       string
	allowCrossProviderOn429 bool
	workspace               string
	threadID                string
}

type providerPreset struct {
	BaseURL      string
	DefaultModel string
	EnvKey       string
}

var presets = map[string]providerPreset{
	"deepseek":   {BaseURL: "https://api.deepseek.com/chat/completions", DefaultModel: "deepseek-chat", EnvKey: "DEEPSEEK_API_KEY"},
	"openrouter": {BaseURL: "https://openrouter.ai/api/v1/chat/completions", DefaultModel: "deepseek/deepseek-chat", EnvKey: "OPENROUTER_API_KEY"},
	"openai":     {BaseURL: "https://api.openai.com/v1/chat/completions", DefaultModel: "gpt-4o", EnvKey: "OPENAI_API_KEY"},
	"groq":       {BaseURL: "https://api.groq.com/openai/v1/chat/completions", DefaultModel: "llama-3.3-70b-versatile", EnvKey: "GROQ_API_KEY"},
	"gemini":     {BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions", DefaultModel: "gemini-2.5-pro", EnvKey: "GEMINI_API_KEY"},
	"xai":        {BaseURL: "https://api.x.ai/v1/chat/completions", DefaultModel: "grok-2-latest", EnvKey: "XAI_API_KEY"},
	"ollama":     {BaseURL: "http://localhost:11434/v1/chat/completions", DefaultModel: "qwen2.5-coder:7b", EnvKey: ""},
}

// ResolveConfig merges CLI flags, session.db settings, environment variables, and credentials.json
func ResolveConfig(engine *core.Engine, cfg Config) Config {
	explicitProvider := cfg.Provider != ""
	if cfg.Provider == "" && engine != nil {
		cfg.Provider, _ = engine.GetProjectSetting("provider")
	}
	if cfg.Provider == "" {
		cfg.Provider = os.Getenv("TETHER_PROVIDER")
	}
	if cfg.Provider == "" {
		// Auto-detect from available API key environment variables
		for _, p := range []string{"deepseek", "openrouter", "openai", "groq", "gemini", "xai"} {
			if os.Getenv(presets[p].EnvKey) != "" {
				cfg.Provider = p
				break
			}
		}
	}
	if cfg.Provider == "" && cfg.APIKey == "" && cfg.BaseURL == "" {
		if creds, err := LoadAllCredentials(); err == nil && len(creds) > 0 {
			for _, p := range []string{"deepseek", "openrouter", "openai", "groq", "gemini", "xai", "ollama"} {
				if entries := creds[p]; len(entries) > 0 {
					for _, e := range entries {
						if e.Enabled && (e.APIKey != "" || p == "ollama") {
							cfg.Provider = p
							break
						}
					}
					if cfg.Provider != "" {
						break
					}
				}
			}
		}
	}
	if cfg.Provider == "" {
		cfg.Provider = "deepseek"
	}

	preset, ok := presets[strings.ToLower(cfg.Provider)]
	var savedEntry *ProviderKeyEntry
	if !explicitProvider || cfg.APIKey == "" {
		if creds, err := LoadAllCredentials(); err == nil {
			entries := creds[strings.ToLower(cfg.Provider)]
			sort.SliceStable(entries, func(i, j int) bool {
				return effectivePrio(entries[i].Priority) < effectivePrio(entries[j].Priority)
			})
			for i := range entries {
				if entries[i].Enabled && (entries[i].APIKey != "" || strings.EqualFold(cfg.Provider, "ollama")) {
					savedEntry = &entries[i]
					break
				}
			}
		}
	}

	if cfg.BaseURL == "" && engine != nil {
		cfg.BaseURL, _ = engine.GetProjectSetting("base_url")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = os.Getenv("TETHER_BASE_URL")
	}
	if cfg.BaseURL == "" && savedEntry != nil && savedEntry.BaseURL != "" {
		cfg.BaseURL = savedEntry.BaseURL
	}
	if cfg.BaseURL == "" && ok {
		cfg.BaseURL = preset.BaseURL
	}

	if cfg.Model == "" && engine != nil {
		cfg.Model, _ = engine.GetProjectSetting("model")
	}
	if cfg.Model == "" {
		cfg.Model = os.Getenv("TETHER_MODEL")
	}
	if cfg.Model == "" && savedEntry != nil && savedEntry.Model != "" {
		cfg.Model = savedEntry.Model
	}
	if cfg.Model == "" && ok {
		cfg.Model = preset.DefaultModel
	}

	if cfg.APIKey == "" && ok && preset.EnvKey != "" {
		cfg.APIKey = os.Getenv(preset.EnvKey)
	}
	if cfg.APIKey == "" {
		cfg.APIKey = os.Getenv("TETHER_API_KEY")
	}
	if cfg.APIKey == "" && engine != nil {
		cfg.APIKey, _ = engine.GetProjectSetting("api_key")
	}
	if cfg.APIKey == "" && savedEntry != nil {
		cfg.APIKey = savedEntry.APIKey
	}
	if cfg.MaxSteps <= 0 {
		cfg.MaxSteps = 0 // 0 = Unlimited steps (guarded by stuck_detection & EpisodicCondenser)
		// Project setting > built-in default, but an explicit flag still wins
		// because it arrives with MaxSteps already set.
		if engine != nil {
			if v, err := engine.GetProjectSetting("max_steps"); err == nil && v != "" {
				if v == "35" || v == "80" || v == "200" {
					// Migrate legacy hardcoded Web UI / CLI step caps to Unlimited (0)
					_ = engine.SetProjectSetting("max_steps", "0")
				} else if n, err := strconv.Atoi(v); err == nil && n > 0 {
					cfg.MaxSteps = n
				}
			}
		}
	}
	if cfg.Out == nil {
		cfg.Out = os.Stdout
	}
	return cfg
}

// Runner executes the Tether-anchored autonomous agent loop for any LLM API
type Runner struct {
	mu        sync.RWMutex
	engine    *core.Engine
	hooks     *hooks.Handler
	mcp       *mcp.Server
	cfg       Config
	client    *http.Client
	history   []chatMessage
	agentType string

	depth            int
	crewID           string
	usageID          string
	threadID         string
	turnSeq          atomic.Uint64
	sameProviderCrew bool
	readOnlyCrew     bool

	// Immutable Tier 0-3 session head & frozen tool schema (KV-cache head).
	frozenSystemPrompt   string
	frozenTools          []openAITool
	frozenExtTools       map[string]mcp.ExternalTool
	mcpResyncPending     bool
	alwaysUseMCP         bool
	baselineRepoMapFiles map[string]bool
	activeFileHashes     map[string]string
	lastPromptMode       string
	lastTodoDigest       string
	pendingTailNotices   []string

	extMCP       *mcp.ClientManager
	keyPool      *KeyPool
	keyGate      *KeyGate
	pinnedKeyID  string
	usageTracker *UsageTracker
	crews        map[string]*crewHandle

	lastBtwQuestion string
	lastBtwAnswer   string

	// turnMu serializes runWithOptions so a forced abort timeout cannot overlap two turns.
	turnMu sync.Mutex

	// DeepSeek Context Caching & TTFT metrics from the latest API call
	lastTTFT            time.Duration
	lastCacheHitTokens  int
	lastCacheMissTokens int

	outMu sync.Mutex

	lastUserActivity  time.Time
	warmCacheMu       sync.Mutex
	warmCachePings    int
	warmCacheDisabled bool

	activityPhase     string
	activityDetail    string
	activityStartedAt int64
	lastActivityAt    int64
	stuckStreakCount  int
	lastStuckSig      string
	activeTurnID      string
	activeStep        int
	condenseEpoch     int

	onEvent  func(kind, detail string)
	execTool func(toolCall) string
}

func NewRunner(engine *core.Engine, cfg Config) *Runner {
	bootstrapSubstrate(engine)
	explicit := cfg.BaseURL != "" || cfg.APIKey != ""
	resolved := ResolveConfig(engine, cfg)
	client := &http.Client{Timeout: 120 * time.Second}

	mcpSrv := mcp.NewServer(engine)
	mcpSrv.SetActorID("main")
	mcpSrv.SetActorName("Main Agent")

	threadID := ""
	if engine != nil {
		threadID = engine.SessionID
		_, _ = engine.EnsureThread(threadID, "Main Thread")
	}

	gate := cfg.SharedKeyGate
	if gate == nil {
		gate = NewKeyGate(cfg.MaxInFlightPerKey)
	}

	r := &Runner{
		engine:           engine,
		hooks:            hooks.NewHandler(engine),
		mcp:              mcpSrv,
		cfg:              resolved,
		client:           client,
		agentType:        "main",
		usageID:          "main",
		threadID:         threadID,
		keyGate:          gate,
		usageTracker:     NewUsageTracker(),
		activeFileHashes: make(map[string]string),
		crews:            make(map[string]*crewHandle),
		lastUserActivity: time.Now(),
	}

	if engine != nil && threadID != "" {
		r.hydrateTelemetryStateLocked(threadID)
	}

	if cfg.ExternalMCP != nil {
		r.extMCP = cfg.ExternalMCP
	} else if engine != nil && engine.Workspace != "" {
		r.extMCP = mcp.NewClientManager(engine.Workspace)
	}

	if cfg.SharedKeyPool != nil {
		r.keyPool = cfg.SharedKeyPool
	} else if explicit && os.Getenv("TETHER_CONFIG_DIR") == "" {
		// Isolate explicit test/flag configurations from user's global ~/.config/tether.
		r.keyPool = NewKeyPoolWithCandidates(engine, client, []KeyCandidate{{
			Provider: resolved.Provider,
			Entry: ProviderKeyEntry{
				Label:    resolved.Provider,
				APIKey:   resolved.APIKey,
				BaseURL:  resolved.BaseURL,
				Model:    resolved.Model,
				Priority: 1,
				Enabled:  true,
			},
		}})
	} else {
		r.keyPool = NewKeyPool(engine, client)
		if resolved.APIKey != "" && !poolHasKey(r.keyPool, resolved.Provider, resolved.APIKey) {
			cands := append([]KeyCandidate{{
				Provider: resolved.Provider,
				Entry: ProviderKeyEntry{
					Label:    resolved.Provider,
					APIKey:   resolved.APIKey,
					BaseURL:  resolved.BaseURL,
					Model:    resolved.Model,
					Priority: 1,
					Enabled:  true,
				},
			}}, r.keyPool.Candidates()...)
			r.keyPool = NewKeyPoolWithCandidates(engine, client, cands)
		}
	}

	if r.keyPool != nil {
		if r.keyPool.KeyGate() == nil {
			r.keyPool.SetKeyGate(r.keyGate)
		} else if cfg.SharedKeyGate == nil {
			r.keyGate = r.keyPool.KeyGate()
		}
	}

	if r.keyPool != nil && r.keyPool.Len() > 0 {
		if cand, ok := r.keyPool.SelectKey(context.Background(), r.cfg.Provider, r.cfg.Model); ok {
			r.applyKeyCandidate(cand, !explicit)
		}
	}
	return r
}

func poolHasKey(pool *KeyPool, provider, apiKey string) bool {
	if pool == nil {
		return false
	}
	for _, c := range pool.Candidates() {
		if strings.EqualFold(c.Provider, provider) && c.Entry.APIKey == apiKey {
			return true
		}
	}
	return false
}

// SetKeyPool attaches a custom KeyPool and selects/pins its initial key.
func (r *Runner) SetKeyPool(pool *KeyPool) {
	r.mu.Lock()
	r.keyPool = pool
	r.pinnedKeyID = ""
	prov, model := r.cfg.Provider, r.cfg.Model
	gate := r.keyGate
	r.mu.Unlock()
	if pool != nil {
		if pool.KeyGate() == nil && gate != nil {
			pool.SetKeyGate(gate)
		} else if pool.KeyGate() != nil {
			r.mu.Lock()
			r.keyGate = pool.KeyGate()
			r.mu.Unlock()
		}
		if pool.Len() > 0 {
			if cand, ok := pool.SelectKey(context.Background(), prov, model); ok {
				r.applyKeyCandidate(cand, true)
			}
		}
	}
}

// KeyGate returns the concurrency gate governing LLM requests for this runner.
func (r *Runner) KeyGate() *KeyGate {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.keyGate
}

// SetKeyGate attaches a shared KeyGate to this runner and its active KeyPool.
func (r *Runner) SetKeyGate(gate *KeyGate) {
	if gate == nil {
		return
	}
	r.mu.Lock()
	r.keyGate = gate
	pool := r.keyPool
	r.mu.Unlock()
	if pool != nil {
		pool.SetKeyGate(gate)
	}
}

// SetExternalMCP replaces the optional external MCP client manager.
// Already-frozen session tools remain immutable to preserve KV-cache stability.
func (r *Runner) SetExternalMCP(mgr *mcp.ClientManager) {
	r.mu.Lock()
	r.extMCP = mgr
	r.mu.Unlock()
}

// ExternalMCP returns the Runner's external MCP client manager.
func (r *Runner) ExternalMCP() *mcp.ClientManager {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.extMCP
}

// Close releases active Crew leases and shuts down external MCP connections cleanly.
func (r *Runner) Close() error {
	if r == nil {
		return nil
	}
	r.CloseAllCrews()
	r.mu.RLock()
	depth := r.depth
	mgr := r.extMCP
	r.mu.RUnlock()
	if depth == 0 && mgr != nil {
		return mgr.Close()
	}
	return nil
}

// KeyPool returns the active KeyPool attached to the runner.
func (r *Runner) KeyPool() *KeyPool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.keyPool
}

// PinnedKeyID returns the currently pinned session key ID.
func (r *Runner) PinnedKeyID() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.pinnedKeyID
}

// Engine returns the Runner's attached substrate Engine.
func (r *Runner) Engine() *core.Engine {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.engine
}

// ContextWindowTokens returns the active configured context window budget.
func (r *Runner) ContextWindowTokens() int {
	if r == nil {
		return defaultContextWindowTokens
	}
	return r.condenserConfig().ContextWindowTokens
}

// ReloadKeyPool reloads credentials.json into the Runner's KeyPool and applies
// an initial healthy key if the active key is unset or no longer present.
func (r *Runner) ReloadKeyPool() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	pool := r.keyPool
	eng := r.engine
	client := r.client
	prov := r.cfg.Provider
	model := r.cfg.Model
	if pool == nil {
		pool = NewKeyPool(eng, client)
		r.keyPool = pool
	}
	r.mu.Unlock()

	if err := pool.ReloadFromDisk(); err != nil {
		return err
	}
	if cand, ok := pool.SelectKey(context.Background(), prov, model); ok {
		r.applyKeyCandidate(cand, false)
	} else {
		r.mu.Lock()
		r.cfg.APIKey = loadSavedKey(prov)
		r.mu.Unlock()
	}
	return nil
}

// ProviderPresetInfo exposes non-secret provider metadata and curated models.
type ProviderPresetInfo struct {
	Name         string      `json:"name"`
	BaseURL      string      `json:"base_url"`
	DefaultModel string      `json:"default_model"`
	EnvKey       string      `json:"env_key,omitempty"`
	Models       []ui.Choice `json:"models,omitempty"`
}

// ListProviderPresets returns all built-in provider presets in stable order.
func ListProviderPresets() []ProviderPresetInfo {
	names := providerNames()
	out := make([]ProviderPresetInfo, 0, len(names))
	for _, name := range names {
		p := presets[name]
		out = append(out, ProviderPresetInfo{
			Name:         name,
			BaseURL:      p.BaseURL,
			DefaultModel: p.DefaultModel,
			EnvKey:       p.EnvKey,
			Models:       modelsFor(name),
		})
	}
	return out
}

// SetOnEvent installs an optional structured event observer (e.g. for keys.switched, stream.retry_reset).
func (r *Runner) SetOnEvent(fn func(kind, detail string)) {
	r.mu.Lock()
	r.onEvent = fn
	r.mu.Unlock()
}

func (r *Runner) hasOnEvent() bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	ok := r.onEvent != nil
	r.mu.RUnlock()
	return ok
}

func (r *Runner) notifyEvent(kind, detail string) {
	if r == nil {
		return
	}
	r.mu.RLock()
	cb := r.onEvent
	r.mu.RUnlock()
	if cb != nil {
		cb(kind, detail)
	}
}

func (r *Runner) snapshotCallConfig() callSnapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	idle := r.cfg.StreamIdleTimeout
	if idle <= 0 {
		idle = defaultStreamIdleTimeout
	}
	ws := ""
	if r.engine != nil {
		ws = r.engine.Workspace
	}
	return callSnapshot{
		provider:                r.cfg.Provider,
		baseURL:                 r.cfg.BaseURL,
		apiKey:                  r.cfg.APIKey,
		model:                   r.cfg.Model,
		pinnedKeyID:             r.pinnedKeyID,
		idleTimeout:             idle,
		anthropicCacheTTL:       r.cfg.AnthropicCacheTTL,
		allowCrossProviderOn429: r.cfg.AllowCrossProviderOn429,
		workspace:               ws,
		threadID:                r.threadID,
	}
}

func (r *Runner) effectiveThreadIDLocked() string {
	if r.threadID != "" {
		return r.threadID
	}
	if r.engine != nil {
		return r.engine.SessionID
	}
	return ""
}

// ThreadID returns the active conversation thread ID.
func (r *Runner) ThreadID() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.effectiveThreadIDLocked()
}

// SetThreadID switches the active thread ID without mutating history.
func (r *Runner) SetThreadID(threadID string) {
	r.mu.Lock()
	r.threadID = strings.TrimSpace(threadID)
	r.mu.Unlock()
}

// LoadThread loads persisted conversation events for threadID into r.history
// while preserving the frozen Tier 0-3 session head.
func (r *Runner) LoadThread(threadID string) error {
	if r.engine == nil {
		return fmt.Errorf("runner has no active engine")
	}
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return fmt.Errorf("thread_id required")
	}
	if _, err := r.engine.GetThread(threadID); err != nil {
		return err
	}
	events, err := r.engine.ListThreadEventsForLoad(threadID, r.crewID, 500)
	if err != nil {
		return err
	}

	r.ClearHistory()
	r.SetThreadID(threadID)
	head, _ := r.ensureFrozenHead()

	// Find the latest condensation checkpoint so we load the condensed history + subsequent events.
	startIdx := 0
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Role == "condensation" {
			startIdx = i
			break
		}
	}

	restored := []chatMessage{{Role: "system", Content: head}}
	for _, ev := range events[startIdx:] {
		if ev.Role == "condensation" {
			var p condensationCheckpointPayload
			if json.Unmarshal([]byte(ev.PayloadJSON), &p) != nil {
				continue
			}
			// Preferred path: the checkpoint carries the exact post-condensation history,
			// so the restored context matches what the model actually saw. The checkpoint
			// already embeds the frozen head as messages[0]; re-adding it would duplicate
			// the Tier 0-3 system prompt.
			if len(p.Messages) > 0 {
				msgs := p.Messages
				if msgs[0].Role == "system" {
					msgs = msgs[1:]
				}
				restored = append(restored, msgs...)
				continue
			}
			// Legacy checkpoints (pre-v6) only stored the summary text.
			if p.Summary != "" {
				restored = append(restored, chatMessage{
					Role:    "user",
					Content: "[Episodic Condensation Summary]\n" + p.Summary,
				})
			}
			continue
		}
		var msg chatMessage
		if json.Unmarshal([]byte(ev.PayloadJSON), &msg) == nil && msg.Role != "" {
			if len(restored) == 1 && msg.Role == "tool" {
				continue
			}
			restored = append(restored, msg)
		}
	}
	if len(restored) > 1 {
		r.mu.Lock()
		r.history = restored
		r.hydrateTelemetryStateLocked(threadID)
		r.mu.Unlock()
	} else {
		r.mu.Lock()
		r.hydrateTelemetryStateLocked(threadID)
		r.mu.Unlock()
	}
	return nil
}

// HasHistory reports whether the runner currently holds in-memory conversation messages.
func (r *Runner) HasHistory() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.history) > 0
}

// HasConfiguredAPIKey reports whether the runner has a usable API key (from config,
// env vars, or flags) or uses local Ollama.
func (r *Runner) HasConfiguredAPIKey() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if strings.EqualFold(strings.TrimSpace(r.cfg.Provider), "ollama") {
		return true
	}
	return strings.TrimSpace(r.cfg.APIKey) != ""
}

// commitPartialTurnHistory persists any completed steps when a turn exits early due to
// API error or cancellation, closing any dangling assistant tool_calls so both r.history
// and SQLite stay balanced and crash-safe.
func (r *Runner) commitPartialTurnHistory(messages []chatMessage, usageID string) {
	if len(messages) == 0 {
		return
	}
	last := messages[len(messages)-1]
	if last.Role == "assistant" && len(last.ToolCalls) > 0 {
		for _, tc := range last.ToolCalls {
			toolMsg := chatMessage{
				Role:       "tool",
				ToolCallID: tc.ID,
				Content:    "[interrupted: turn aborted before tool completed]",
			}
			messages = append(messages, toolMsg)
			r.persistMessageEvent("tool", usageID, toolMsg)
		}
	}
	r.mu.Lock()
	r.history = append([]chatMessage(nil), messages...)
	r.mu.Unlock()
}

type persistedMessageEvent struct {
	chatMessage
	Visibility        string   `json:"visibility,omitempty"` // "visible" | "process" | "internal"
	Channel           string   `json:"channel,omitempty"`    // "chat" | "background"
	Provider          string   `json:"provider,omitempty"`
	Model             string   `json:"model,omitempty"`
	DisplayContent    string   `json:"display_content,omitempty"`
	ContextInjections []string `json:"context_injections,omitempty"`
}

func extractTurnContextInjections(fullContent string) (string, []string) {
	const openTag = "<tether_turn_context>"
	const closeTag = "</tether_turn_context>"
	start := strings.Index(fullContent, openTag)
	if start < 0 {
		return strings.TrimSpace(fullContent), nil
	}
	end := strings.Index(fullContent[start:], closeTag)
	if end < 0 {
		return strings.TrimSpace(fullContent), nil
	}
	block := fullContent[start+len(openTag) : start+end]
	var lines []string
	for _, ln := range strings.Split(block, "\n") {
		t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ln), "-"))
		if t != "" {
			lines = append(lines, t)
		}
	}
	clean := strings.TrimSpace(fullContent[:start] + fullContent[start+end+len(closeTag):])
	return clean, lines
}

func (r *Runner) persistMessageEvent(role, usageID string, msg chatMessage) {
	_ = r.persistMessageEventWithMeta(role, usageID, "", "", "", msg)
}

func (r *Runner) persistMessageEventWithMeta(role, usageID, turnID, toolName, targetPath string, msg chatMessage) int {
	r.mu.RLock()
	eng := r.engine
	threadID := r.effectiveThreadIDLocked()
	crewID := r.crewID
	prov := r.cfg.Provider
	model := r.cfg.Model
	if turnID == "" {
		turnID = r.activeTurnID
	}
	r.mu.RUnlock()
	if eng == nil || threadID == "" {
		return 0
	}
	if usageID == "" {
		usageID = "main"
	}
	ev := persistedMessageEvent{
		chatMessage: msg,
	}
	switch role {
	case "user":
		ev.Visibility = "visible"
		ev.Channel = "chat"
		if clean, inj := extractTurnContextInjections(msg.Content); len(inj) > 0 {
			ev.DisplayContent = clean
			ev.ContextInjections = inj
		}
	case "assistant":
		ev.Provider = prov
		ev.Model = model
		if strings.TrimSpace(msg.Content) == "" && strings.TrimSpace(msg.ReasoningContent) == "" && len(msg.ToolCalls) > 0 {
			ev.Visibility = "process"
			ev.Channel = "background"
		} else {
			ev.Visibility = "visible"
			ev.Channel = "chat"
		}
	case "tool":
		ev.Visibility = "process"
		ev.Channel = "background"
	default:
		ev.Visibility = "process"
		ev.Channel = "background"
	}

	payload, err := json.Marshal(ev)
	if err != nil {
		return 0
	}
	appended, err := eng.AppendThreadEvent(core.ConversationEvent{
		ThreadID:    threadID,
		CrewID:      crewID,
		TurnID:      turnID,
		Role:        role,
		UsageID:     usageID,
		Visibility:  ev.Visibility,
		Channel:     ev.Channel,
		ToolName:    toolName,
		TargetPath:  targetPath,
		PayloadJSON: string(payload),
		TokenEst:    EstimateMessagesTokens([]chatMessage{msg}),
	})
	if err != nil {
		return 0
	}
	return appended.Seq
}

// persistPausedEvent records a visible "paused" card to conversation_events when
// stuck_detection pauses a turn. Notice PayloadJSON omits "role" intentionally so
// LoadThreadHistory skips it during LLM prompt reconstruction while Web UI / exports see it.
func (r *Runner) persistPausedEvent(se *StuckError) {
	if r == nil || se == nil {
		return
	}
	r.mu.RLock()
	eng := r.engine
	threadID := r.effectiveThreadIDLocked()
	crewID := r.crewID
	turnID := r.activeTurnID
	r.mu.RUnlock()
	if eng == nil || threadID == "" {
		return
	}
	usageID := "main"
	if crewID != "" {
		usageID = "crew:" + crewID
	}
	payload, err := json.Marshal(map[string]any{
		"kind":       "paused",
		"content":    se.Error(),
		"visibility": "visible",
		"channel":    "chat",
		"pause_meta": map[string]any{
			"reason":     "stuck_detection",
			"kind":       se.Kind,
			"tool":       se.Tool,
			"args_brief": se.ArgsBrief,
			"repeat":     se.Repeat,
			"hint":       se.Hint,
			"resumable":  se.Resumable,
		},
	})
	if err != nil {
		return
	}
	_, _ = eng.AppendThreadEvent(core.ConversationEvent{
		ThreadID:    threadID,
		CrewID:      crewID,
		TurnID:      turnID,
		Role:        "paused",
		UsageID:     usageID,
		Visibility:  "visible",
		Channel:     "chat",
		ToolName:    se.Tool,
		PayloadJSON: string(payload),
		TokenEst:    (len(se.Error()) + 3) / 4,
	})
}

func (r *Runner) recordCallUsageWithID(usageID string, u apiUsage) {
	ctxWin := r.condenserConfig().ContextWindowTokens
	r.mu.Lock()
	if u.ttft > 0 {
		r.lastTTFT = u.ttft
	}
	if u.cacheHit > 0 || u.cacheMiss > 0 {
		r.lastCacheHitTokens = u.cacheHit
		r.lastCacheMissTokens = u.cacheMiss
	}
	tracker := r.usageTracker
	r.mu.Unlock()

	if tracker != nil {
		tracker.Record(usageID, u, ctxWin)
	}
}

func (r *Runner) outWriter() io.Writer {
	r.mu.RLock()
	out := r.cfg.Out
	r.mu.RUnlock()
	return out
}

func (r *Runner) writef(out io.Writer, format string, args ...any) {
	if out == nil {
		out = r.outWriter()
	}
	if out == nil {
		return
	}
	r.outMu.Lock()
	defer r.outMu.Unlock()
	fmt.Fprintf(out, format, args...)
}

func (r *Runner) emitNotice(kind, detail string, out io.Writer, onDelta func(kind, text string)) {
	switch kind {
	case "keys.switched":
		r.writef(out, "🔑 [keys.switched] %s\n", detail)
	case "stream.retry_reset":
		r.writef(out, "↻ [stream.retry_reset] %s\n", detail)
	case "stuck_detection":
		r.writef(out, "🛑 [stuck_detection] %s\n", detail)
	default:
		r.writef(out, "ℹ [%s] %s\n", kind, detail)
	}
	emitDelta(onDelta, kind, detail)
	r.mu.RLock()
	cb := r.onEvent
	r.mu.RUnlock()
	if cb != nil {
		cb(kind, detail)
	}
}

func (r *Runner) applyKeyCandidate(cand KeyCandidate, updateModelAndURL bool) {
	r.applyKeyCandidateWithPin(cand, updateModelAndURL, true)
}

func (r *Runner) applyKeyCandidateWithPin(cand KeyCandidate, updateModelAndURL, persistPin bool) {
	r.mu.Lock()
	prevProvider := r.cfg.Provider
	r.cfg.Provider = cand.Provider
	r.cfg.APIKey = cand.Entry.APIKey
	if updateModelAndURL || cand.Entry.BaseURL != "" || !strings.EqualFold(prevProvider, cand.Provider) || r.cfg.BaseURL == "" {
		if effURL := cand.EffectiveBaseURL(); effURL != "" {
			r.cfg.BaseURL = effURL
		}
	}
	pool := r.keyPool
	modelBlocked := pool != nil && r.cfg.Model != "" && pool.IsCapabilityBlocked(cand.Entry.ID, r.cfg.Model)
	if !strings.EqualFold(prevProvider, cand.Provider) || cand.Entry.Model != "" || r.cfg.Model == "" || modelBlocked {
		if effModel := cand.EffectiveModel(); effModel != "" {
			r.cfg.Model = effModel
		}
	}
	r.pinnedKeyID = cand.Entry.ID
	r.mu.Unlock()

	if persistPin && pool != nil {
		pool.SetPinnedKeyID(cand.Entry.ID)
	}
}

// bootstrapSubstrate ensures project settings and FTS5 Markdown docs KB are populated on first launch
func bootstrapSubstrate(engine *core.Engine) {
	if engine == nil {
		return
	}
	if settings, err := engine.GetAllProjectSettings(); err == nil && len(settings) == 0 {
		for k, v := range core.DetectProjectSettings(engine.Workspace) {
			_ = engine.SetProjectSetting(k, v)
		}
	}
	if stats, err := engine.KBStatus(); err == nil && stats.TotalFiles == 0 {
		_, _ = engine.IndexDirectory(engine.Workspace, nil)
	}
}

type chatMessage struct {
	Role             string     `json:"role"`
	Content          string     `json:"content,omitempty"`
	ReasoningContent string     `json:"reasoning_content,omitempty"`
	ToolCalls        []toolCall `json:"tool_calls,omitempty"`
	ToolCallID       string     `json:"tool_call_id,omitempty"`
	Prefix           bool       `json:"prefix,omitempty"`
}

type toolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function functionCall `json:"function"`
}

type functionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type openAITool struct {
	Type     string         `json:"type"`
	Function openAIFunction `json:"function"`
}

type openAIFunction struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters"`
}

// undo restores the files captured during a turn. When turn is empty the most
// recently snapshotted turn is used. It reports progress on the REPL output and
// never returns an error: an undo that cannot run is a message, not a crash.
func (r *Runner) undo(turn string) {
	r.undoTo(turn, r.outWriter())
}

func (r *Runner) undoTo(turn string, out io.Writer) {
	store := snapshot.New(r.engine.Workspace)

	if turn == "" {
		last, err := store.LastTurn()
		if err != nil {
			r.writef(out, "✖ Could not read snapshots: %v\n\n", err)
			return
		}
		if last == "" {
			r.writef(out, "ℹ Nothing to undo — no snapshot recorded yet.\n")
			r.writef(out, "  Snapshots are taken before each file write, so run the agent first.\n\n")
			return
		}
		turn = last
	}

	restored, err := store.Restore(turn, r.engine.Workspace)
	if len(restored) == 0 && err == nil {
		r.writef(out, "ℹ Turn %s had no captured files.\n\n", ui.Bold(turn))
		return
	}
	for _, path := range restored {
		r.writef(out, "↩ restored %s\n", path)
	}
	if len(restored) > 0 {
		r.QueueTailNotice(fmt.Sprintf("User ran /undo for turn %s; restored %d file(s): %s", turn, len(restored), strings.Join(restored, ", ")))
	}
	if err != nil {
		r.writef(out, "⚠ Undo partially failed for turn %s: %v\n", ui.Bold(turn), err)
		r.writef(out, "  Files listed above were restored; the rest were left untouched.\n\n")
		return
	}
	r.writef(out, "✓ Undo complete — %d file(s) restored from turn %s.\n\n", len(restored), ui.Bold(turn))
}

func (r *Runner) ensureActiveKey(ctx context.Context) error {
	r.mu.RLock()
	pool := r.keyPool
	snap := callSnapshot{
		provider:    r.cfg.Provider,
		baseURL:     r.cfg.BaseURL,
		apiKey:      r.cfg.APIKey,
		model:       r.cfg.Model,
		pinnedKeyID: r.pinnedKeyID,
	}
	r.mu.RUnlock()

	if pool != nil && pool.Len() > 0 && (snap.pinnedKeyID == "" || (snap.apiKey == "" && !strings.EqualFold(snap.provider, "ollama"))) {
		if cand, ok := pool.SelectKey(ctx, snap.provider, snap.model); ok {
			r.applyKeyCandidate(cand, snap.baseURL == "")
			snap = r.snapshotCallConfig()
		}
	}
	if !strings.EqualFold(snap.provider, "ollama") && strings.TrimSpace(snap.apiKey) == "" {
		return fmt.Errorf("missing API key for provider %q (set %s or TETHER_API_KEY)", snap.provider, presets[snap.provider].EnvKey)
	}
	return nil
}

// SetMaxSteps updates the active runner's step cap at runtime (0 = unlimited).
func (r *Runner) SetMaxSteps(n int) {
	if n < 0 {
		n = 0
	}
	r.mu.Lock()
	r.cfg.MaxSteps = n
	r.mu.Unlock()
}

func (r *Runner) nextTurnID() string {
	seq := r.turnSeq.Add(1)
	ts := time.Now().UTC().Format("20060102T150405.000")
	r.mu.RLock()
	crewID := r.crewID
	r.mu.RUnlock()
	if crewID != "" {
		return fmt.Sprintf("%s-%s-%d", crewID, ts, seq)
	}
	return fmt.Sprintf("turn-%s-%d", ts, seq)
}

// Run executes a prompt through the immutable Tier 0-3 + Append-Only LLM Tool Loop.
func (r *Runner) Run(ctx context.Context, prompt string) (string, error) {
	return r.runWithOptions(ctx, prompt, nil, nil)
}

type turnSetup struct {
	turnID       string
	effectiveOut io.Writer
	maxSteps     int
	snapProv     string
	usageID      string
	userMsg      chatMessage
	staged       stagedTurnDelta
	apiTools     []openAITool
	messages     []chatMessage
}

func (r *Runner) prepareTurn(ctx context.Context, prompt string, out io.Writer) turnSetup {
	turnID := r.nextTurnID()
	head, apiTools := r.ensureSessionHeadForTurn(ctx, prompt)
	userContent, staged := r.prepareTurnUserContent(prompt)

	r.mu.Lock()
	r.lastUserActivity = time.Now()
	effectiveOut := out
	if effectiveOut == nil {
		effectiveOut = r.cfg.Out
	}
	maxSteps := r.cfg.MaxSteps
	snapProv := r.cfg.Provider
	crewID := r.crewID
	usageID := r.usageID
	if usageID == "" {
		usageID = "main"
	}
	historyCopy := make([]chatMessage, len(r.history))
	copy(historyCopy, r.history)
	r.mu.Unlock()

	if r.mcp != nil && r.engine != nil {
		r.mcp.SetSnapshotContext(snapshot.New(r.engine.Workspace), turnID, crewID)
	}

	userMsg := chatMessage{Role: "user", Content: userContent}
	var messages []chatMessage
	if len(historyCopy) == 0 {
		messages = []chatMessage{{Role: "system", Content: head}, userMsg}
	} else {
		// Strict Append-Only: NEVER overwrite messages[0] or mutate prior history entries.
		messages = append(historyCopy, userMsg)
	}

	if should, _ := r.ShouldCondense(messages); should {
		r.emitActivity("condensing", "Compacting conversation context…", "")
		if condensed, res, cerr := r.condenseMessagesWithOptions(ctx, messages, false, true); cerr == nil && res.Condensed {
			messages = condensed
			r.mu.Lock()
			if len(messages) > 1 {
				r.history = append([]chatMessage(nil), messages[:len(messages)-1]...)
			}
			r.invalidateCondensedFileHashesLocked(messages)
			r.mu.Unlock()
		}
	}

	return turnSetup{
		turnID:       turnID,
		effectiveOut: effectiveOut,
		maxSteps:     maxSteps,
		snapProv:     snapProv,
		usageID:      usageID,
		userMsg:      userMsg,
		staged:       staged,
		apiTools:     apiTools,
		messages:     messages,
	}
}

func (r *Runner) wrapStreamDelta(onDelta func(kind, text string)) func(kind, text string) {
	var lastTime int64
	var lastKind string
	return func(kind, text string) {
		if kind == "content" || kind == "reasoning" {
			nowMs := time.Now().UnixMilli()
			if kind != lastKind || nowMs-lastTime >= 1500 {
				lastKind = kind
				lastTime = nowMs
				if kind == "reasoning" {
					r.emitActivity("streaming", "Thinking…", "")
				} else {
					r.emitActivity("streaming", "Writing response…", "")
				}
			}
		}
		if onDelta != nil {
			onDelta(kind, text)
		}
	}
}

func (r *Runner) runWithOptions(ctx context.Context, prompt string, out io.Writer, onDelta func(kind, text string)) (string, error) {
	r.turnMu.Lock()
	defer r.turnMu.Unlock()

	if err := r.ensureActiveKey(ctx); err != nil {
		return "", err
	}

	ts := r.prepareTurn(ctx, prompt, out)
	r.mu.Lock()
	r.activeTurnID = ts.turnID
	r.activeStep = 0
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.activeTurnID = ""
		r.activeStep = 0
		r.mu.Unlock()
	}()
	if r.mcp != nil {
		r.mcp.SetTurnContext(ctx)
		defer r.mcp.SetTurnContext(nil)
	}

	messages := ts.messages
	wrappedOnDelta := r.wrapStreamDelta(onDelta)
	guard := newTurnGuard()
	step0Committed := false

	for step := 0; ts.maxSteps <= 0 || step < ts.maxSteps; step++ {
		r.mu.Lock()
		r.activeStep = step + 1
		r.mu.Unlock()
		if step > 0 {
			messages = r.maybeCondenseMidTurn(ctx, step, messages, guard)
		}

		dispatchPreview := buildStepDispatchPreview(step, prompt, messages)
		r.emitActivityWithMeta("calling_llm", dispatchPreview, "", dispatchActivityMeta{
			Step:          step + 1,
			MessageCount:  len(messages),
			EstTokens:     EstimateMessagesTokens(messages),
			PromptPreview: dispatchPreview,
			Channel:       "chat",
		})

		msg, finishReason, err := r.callAPIWithFailoverUsageID(ctx, ts.usageID, messages, ts.apiTools, ts.effectiveOut, wrappedOnDelta)
		if err == nil {
			if !step0Committed {
				step0Committed = true
				r.commitTurnDelta(ts.staged)
				r.persistMessageEventWithMeta("user", ts.usageID, ts.turnID, "", "", ts.userMsg)
			}
			msg, finishReason, err = r.continueTruncatedProse(ctx, ts.usageID, messages, ts.apiTools, msg, finishReason, ts.effectiveOut, onDelta)
		}
		if err != nil {
			if step0Committed {
				r.commitPartialTurnHistory(messages, ts.usageID)
			}
			return "", err
		}

		messages = r.recordAssistantStep(ts.usageID, messages, msg, ts.effectiveOut, onDelta)
		if len(msg.ToolCalls) == 0 {
			return r.finishTurnSuccess(messages, msg.Content), nil
		}
		if finishReason == "length" {
			messages = r.appendTruncatedToolNudges(step, ts.usageID, messages, ts.effectiveOut)
			continue
		}

		if ctx.Err() != nil {
			r.commitPartialTurnHistory(messages, ts.usageID)
			return "", ctx.Err()
		}
		outcomes, skippedDup := guard.ExecuteWithDedup(ctx, r, msg.ToolCalls, ts.effectiveOut)
		if ctx.Err() != nil {
			guard.FlushToolTraces(r, msg.ToolCalls, outcomes, skippedDup, nil)
			r.commitPartialTurnHistory(messages, ts.usageID)
			return "", ctx.Err()
		}

		stepToolMsgs, trig := guard.ObserveStep(r, msg, outcomes, skippedDup)
		evSeqs := make([]int, len(stepToolMsgs))
		for idx, toolMsg := range stepToolMsgs {
			messages = append(messages, toolMsg)
			tName, tPath := "", ""
			if idx < len(msg.ToolCalls) {
				tName = msg.ToolCalls[idx].Function.Name
				tPath = inspectTargetPath(msg.ToolCalls[idx])
			}
			evSeqs[idx] = r.persistMessageEventWithMeta("tool", ts.usageID, ts.turnID, tName, tPath, toolMsg)
		}
		guard.FlushToolTraces(r, msg.ToolCalls, outcomes, skippedDup, evSeqs)
		if trig != nil {
			if shouldSynthesizeReadOnly(trig, guard.readOnlySteps, r.depth) {
				if ans, ok := r.synthesizeReadOnlyFinal(ctx, ts.usageID, messages, trig, ts.effectiveOut, wrappedOnDelta); ok {
					return ans, nil
				}
			}
			return "", r.buildStuckPause(trig.kind, trig.tool, trig.args, trig.sig, trig.repeat, messages, ts.effectiveOut, onDelta)
		}
	}

	return "", r.pauseAfterMaxSteps(ts.maxSteps, messages)
}

func shouldSynthesizeReadOnly(trig *stuckTrigger, readOnlySteps, depth int) bool {
	if trig == nil || !trig.readOnly || depth != 0 {
		return false
	}
	switch trig.kind {
	case "file_spin", "read_budget", "vendor_spin", "shell_grep_spin":
		return true
	default:
		return readOnlySteps >= 6
	}
}

// synthesizeReadOnlyFinal forces one final tool-free LLM completion when a Main
// read-only exploration loop repeats or hits its read budget, turning a raw
// inspection trace into a usable answer instead of aborting with StuckError.
// Preserves left-to-right KV-cache prefix by sending identical frozenTools with
// tool_choice="none" first, falling back cleanly to tools=nil on provider 400/422.
func (r *Runner) synthesizeReadOnlyFinal(
	ctx context.Context,
	usageID string,
	messages []chatMessage,
	trig *stuckTrigger,
	effectiveOut io.Writer,
	onDelta func(kind, text string),
) (string, bool) {
	if len(messages) == 0 {
		return "", false
	}
	synthMsgs := append([]chatMessage(nil), messages...)
	last := &synthMsgs[len(synthMsgs)-1]
	last.Content += fmt.Sprintf(
		"\n\n[TETHER HARNESS: Read-only exploration halted (%s). Do NOT request further tools; synthesize a clear, complete final answer from the evidence already gathered.]",
		trig.kind,
	)
	r.emitActivityWithMeta("calling_llm", "Synthesizing final answer…", "", dispatchActivityMeta{
		MessageCount: len(synthMsgs),
		EstTokens:    EstimateMessagesTokens(synthMsgs),
		Channel:      "chat",
	})

	r.mu.RLock()
	toolsCopy := append([]openAITool(nil), r.frozenTools...)
	r.mu.RUnlock()

	var synthMsg chatMessage
	var err error
	if len(toolsCopy) > 0 {
		synthMsg, _, err = r.callAPIWithFailoverOptions(ctx, usageID, synthMsgs, toolsCopy, true, effectiveOut, onDelta)
		needsFallback := false
		if err != nil {
			var aerr *apiError
			if errors.As(err, &aerr) && (aerr.StatusCode == http.StatusBadRequest || aerr.StatusCode == http.StatusUnprocessableEntity) {
				needsFallback = true
			}
		} else if len(synthMsg.ToolCalls) > 0 || strings.TrimSpace(synthMsg.Content) == "" {
			needsFallback = true
		}
		if needsFallback {
			synthMsg, _, err = r.callAPIWithFailoverUsageID(ctx, usageID, synthMsgs, nil, effectiveOut, onDelta)
		}
	} else {
		synthMsg, _, err = r.callAPIWithFailoverUsageID(ctx, usageID, synthMsgs, nil, effectiveOut, onDelta)
	}
	if err != nil || len(synthMsg.ToolCalls) > 0 || strings.TrimSpace(synthMsg.Content) == "" {
		return "", false
	}
	messages = r.recordAssistantStep(usageID, messages, synthMsg, effectiveOut, onDelta)
	return r.finishTurnSuccess(messages, synthMsg.Content), true
}

func (r *Runner) recordAssistantStep(usageID string, messages []chatMessage, msg chatMessage, effectiveOut io.Writer, onDelta func(string, string)) []chatMessage {
	if msg.ReasoningContent != "" && onDelta == nil {
		r.writef(effectiveOut, "💭 [reasoning] %s\n", strings.TrimSpace(msg.ReasoningContent))
	}
	if len(msg.ToolCalls) > 0 && strings.TrimSpace(msg.Content) != "" && onDelta == nil {
		r.writef(effectiveOut, "\n%s\n", strings.TrimSpace(msg.Content))
	}
	messages = append(messages, msg)
	r.persistMessageEvent("assistant", usageID, msg)
	return messages
}

func (r *Runner) finishTurnSuccess(messages []chatMessage, content string) string {
	r.mu.Lock()
	r.history = messages
	r.resetStuckStreakLocked()
	r.mu.Unlock()
	r.persistRuntimeState(0)
	return content
}

func (r *Runner) pauseAfterMaxSteps(maxSteps int, messages []chatMessage) error {
	r.mu.Lock()
	r.history = messages
	r.mu.Unlock()
	r.QueueTailNotice(fmt.Sprintf("[paused after %d tool steps — type 'continue' to resume]", maxSteps))
	return fmt.Errorf("paused after %d steps (type 'continue' or 'lanjutkan' to resume)", maxSteps)
}

func (r *Runner) maybeCondenseMidTurn(ctx context.Context, step int, messages []chatMessage, guard *turnGuard) []chatMessage {
	should, _ := r.ShouldCondenseMidTurn(messages)
	if !should {
		return messages
	}
	r.emitActivityWithMeta("condensing", "Compacting conversation context…", "", dispatchActivityMeta{
		Step:         step + 1,
		MessageCount: len(messages),
		EstTokens:    EstimateMessagesTokens(messages),
		Channel:      "background",
	})
	condensed, res, cerr := r.condenseMessages(ctx, messages, true)
	if cerr != nil || !res.Condensed {
		return messages
	}
	guard.Reset()
	r.mu.Lock()
	r.invalidateCondensedFileHashesLocked(condensed)
	r.mu.Unlock()
	return condensed
}

func (r *Runner) continueTruncatedProse(
	ctx context.Context,
	usageID string,
	messages []chatMessage,
	apiTools []openAITool,
	msg chatMessage,
	finishReason string,
	effectiveOut io.Writer,
	onDelta func(kind, text string),
) (chatMessage, string, error) {
	curSnap := r.snapshotCallConfig()
	if finishReason != "length" || len(msg.ToolCalls) > 0 || !supportsPrefixContinuation(curSnap.provider) || strings.TrimSpace(msg.Content) == "" {
		return msg, finishReason, nil
	}
	for range defaultMaxLengthContinue {
		contMsgs := append(append([]chatMessage{}, messages...), chatMessage{
			Role:    "assistant",
			Content: msg.Content,
			Prefix:  true,
		})
		nextMsg, nextFinish, cerr := r.callAPIWithFailoverUsageID(ctx, usageID, contMsgs, apiTools, effectiveOut, onDelta)
		if cerr != nil {
			return msg, finishReason, cerr
		}
		if nextMsg.ReasoningContent != "" {
			msg.ReasoningContent += nextMsg.ReasoningContent
		}
		msg.Content += nextMsg.Content
		if len(nextMsg.ToolCalls) > 0 {
			msg.ToolCalls = nextMsg.ToolCalls
			return msg, nextFinish, nil
		}
		finishReason = nextFinish
		if finishReason != "length" {
			break
		}
	}
	return msg, finishReason, nil
}

// appendTruncatedToolNudges handles finish_reason == "length" inside partial tool_calls:
// never prefill partial JSON; emit an explicit split-chunk nudge so the model retries cleanly.
func (r *Runner) appendTruncatedToolNudges(step int, usageID string, messages []chatMessage, effectiveOut io.Writer) []chatMessage {
	r.writef(effectiveOut, "⚠ [length-limit] tool_calls truncated (finish_reason=length); requesting split-chunk retry\n")
	msgRef := &messages[len(messages)-1]
	for i := range msgRef.ToolCalls {
		if msgRef.ToolCalls[i].ID == "" {
			msgRef.ToolCalls[i].ID = fmt.Sprintf("call_trunc_%d_%d", step, i)
		}
		toolMsg := chatMessage{
			Role:       "tool",
			ToolCallID: msgRef.ToolCalls[i].ID,
			Content: fmt.Sprintf(
				"TRUNCATED TOOL CALL (finish_reason=length) for %s: output hit max_tokens inside tool_calls arguments. Do NOT prefill partial JSON and do NOT repeat a monolithic payload; split into smaller incremental chunks and retry.",
				msgRef.ToolCalls[i].Function.Name,
			),
		}
		messages = append(messages, toolMsg)
		r.persistMessageEvent("tool", usageID, toolMsg)
	}
	return messages
}

func supportsPrefixContinuation(provider string) bool {
	return strings.EqualFold(strings.TrimSpace(provider), "deepseek")
}

func buildStepDispatchPreview(step int, userPrompt string, messages []chatMessage) string {
	if step == 0 {
		return "Analyzing request…"
	}
	toolCount := 0
	assistantIdx := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "tool" {
			toolCount++
		} else {
			if messages[i].Role == "assistant" && len(messages[i].ToolCalls) > 0 {
				assistantIdx = i
			}
			break
		}
	}
	if assistantIdx >= 0 {
		tcs := messages[assistantIdx].ToolCalls
		var labels []string
		for _, tc := range tcs {
			var argMap map[string]any
			_ = json.Unmarshal([]byte(tc.Function.Arguments), &argMap)
			labels = append(labels, FormatToolActivity(tc.Function.Name, argMap))
			if len(labels) == 2 {
				break
			}
		}
		if len(labels) == 1 && len(tcs) == 1 {
			return SanitizeBriefText("Analyzing: "+labels[0], 96)
		}
		if len(labels) > 0 {
			extra := ""
			if len(tcs) > len(labels) {
				extra = fmt.Sprintf(" +%d more", len(tcs)-len(labels))
			}
			return SanitizeBriefText("Analyzing: "+strings.Join(labels, ", ")+extra, 96)
		}
	}
	if toolCount > 0 {
		if toolCount == 1 {
			return "Analyzing 1 tool result…"
		}
		return fmt.Sprintf("Analyzing %d tool results…", toolCount)
	}
	return fmt.Sprintf("Continuing turn (%d messages)", len(messages))
}

func (r *Runner) isInspectableReadOnlyCall(tc toolCall) bool {
	return r.isReadOnlyCall(tc) || (tc.Function.Name == "run_command" && isInspectionShellCommand(tc.Function.Arguments))
}

func (r *Runner) isDuplicateInspectableCall(tc toolCall) bool {
	return r.isInspectableReadOnlyCall(tc)
}

func toolCallSignature(name, rawArgs, result string) string {
	argSum := sha256.Sum256([]byte(strings.TrimSpace(rawArgs)))
	resSum := sha256.Sum256([]byte(strings.TrimSpace(result)))
	return fmt.Sprintf("%s:%x:%x", name, argSum[:8], resSum[:8])
}

func toolCallErrSignature(name, rawArgs string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawArgs)))
	return fmt.Sprintf("err:%s:%x", name, sum[:8])
}

type toolOutcome struct {
	text  string
	isErr bool
}

// executeToolCallsStatus executes contiguous read-only tool calls concurrently (bounded <= 4)
// while preserving exact output order and strictly serializing mutating tools.
func (r *Runner) executeToolCallsStatus(calls []toolCall, out io.Writer) []toolOutcome {
	return r.executeToolCallsStatusWithCtx(context.Background(), calls, out)
}

func (r *Runner) executeToolCallsStatusWithCtx(ctx context.Context, calls []toolCall, out io.Writer) []toolOutcome {
	var execFn func(toolCall) toolOutcome
	if r.execTool != nil {
		execFn = func(tc toolCall) toolOutcome {
			if ctx.Err() != nil {
				return toolOutcome{text: "turn aborted", isErr: true}
			}
			return toolOutcome{text: r.execTool(tc)}
		}
	} else {
		execFn = func(tc toolCall) toolOutcome {
			if ctx.Err() != nil {
				return toolOutcome{text: "turn aborted", isErr: true}
			}
			txt, isErr := r.executeGuardedToolStatusWithCtx(ctx, tc, out)
			return toolOutcome{text: txt, isErr: isErr}
		}
	}
	results := make([]toolOutcome, len(calls))
	for i := 0; i < len(calls); {
		if ctx.Err() != nil {
			for k := i; k < len(calls); k++ {
				results[k] = toolOutcome{text: "turn aborted", isErr: true}
			}
			break
		}
		if r.isReadOnlyCall(calls[i]) {
			j := i + 1
			for j < len(calls) && r.isReadOnlyCall(calls[j]) {
				j++
			}
			if j-i == 1 {
				results[i] = execFn(calls[i])
			} else {
				sem := make(chan struct{}, defaultMaxParallelReadTools)
				var wg sync.WaitGroup
				for k := i; k < j; k++ {
					wg.Add(1)
					go func(idx int, tc toolCall) {
						defer wg.Done()
						sem <- struct{}{}
						defer func() { <-sem }()
						results[idx] = execFn(tc)
					}(k, calls[k])
				}
				wg.Wait()
			}
			i = j
			continue
		}

		// Concurrent Crew Spawning: when Main dispatches multiple crew_create calls in one step,
		// run the isolated Crew workers in parallel so their proposals/tasks execute simultaneously.
		if calls[i].Function.Name == "crew_create" && r.execTool == nil {
			j := i + 1
			for j < len(calls) && calls[j].Function.Name == "crew_create" {
				j++
			}
			if j-i > 1 {
				var wg sync.WaitGroup
				for k := i; k < j; k++ {
					wg.Add(1)
					go func(idx int, tc toolCall) {
						defer wg.Done()
						results[idx] = execFn(tc)
					}(k, calls[k])
				}
				wg.Wait()
				i = j
				continue
			}
		}

		// Parallel Batch Approval Pre-Flight: when a turn step contains multiple mutating
		// tool calls (e.g. 5 write_file / edit_file / run_command calls), fire all required
		// interactive approval gates in parallel so the user sees all 5 in the Approval List
		// at once and can approve them in one batch, then execute the approved mutations in order.
		if r.execTool == nil && r.mcp != nil && r.isBatchPreflightCandidate(calls[i]) {
			j := i + 1
			for j < len(calls) && r.isBatchPreflightCandidate(calls[j]) {
				j++
			}
			if j-i > 1 {
				batchID := fmt.Sprintf("batch-%d", r.turnSeq.Load())
				batchTotal := j - i
				preflightDenied := make([]string, batchTotal)
				preflightRejected := make([]bool, batchTotal)
				var wg sync.WaitGroup
				for k := i; k < j; k++ {
					wg.Add(1)
					go func(offset int, tc toolCall) {
						defer wg.Done()
						msg, rej := r.mcp.PreflightMutation(
							tc.Function.Name,
							json.RawMessage(tc.Function.Arguments),
							batchID,
							offset+1,
							batchTotal,
						)
						preflightDenied[offset] = msg
						preflightRejected[offset] = rej
					}(k-i, calls[k])
				}
				wg.Wait()

				for k := i; k < j; k++ {
					offset := k - i
					if preflightRejected[offset] {
						results[k] = toolOutcome{text: preflightDenied[offset], isErr: true}
						continue
					}
					results[k] = execFn(calls[k])
				}
				i = j
				continue
			}
		}

		results[i] = execFn(calls[i])
		i++
	}
	return results
}

func (r *Runner) executeGuardedTool(tc toolCall) string {
	res, _ := r.executeGuardedToolStatus(tc, r.outWriter())
	return res
}

func (r *Runner) executeGuardedToolStatus(tc toolCall, out io.Writer) (string, bool) {
	return r.executeGuardedToolStatusWithCtx(context.Background(), tc, out)
}

func (r *Runner) executeGuardedToolStatusWithCtx(ctx context.Context, tc toolCall, out io.Writer) (string, bool) {
	var argMap map[string]any
	rawArgs := strings.TrimSpace(tc.Function.Arguments)
	if rawArgs != "" && rawArgs != "{}" {
		if err := json.Unmarshal([]byte(rawArgs), &argMap); err != nil {
			// DeepSeek API best practice: strictly validate tool call JSON before execution
			// so hallucinated/truncated JSON is immediately reported back for self-correction.
			return fmt.Sprintf("invalid tool arguments JSON for %s: %v. Please retry with valid JSON.", tc.Function.Name, err), true
		}
	}

	r.mu.RLock()
	roCrew := r.readOnlyCrew
	r.mu.RUnlock()
	if roCrew && r.isMutatingRunnerToolForRunner(tc.Function.Name, argMap) {
		return fmt.Sprintf("DENIED BY TETHER GUARD: read-only crew cannot invoke %s", tc.Function.Name), true
	}

	if isCrewToolName(tc.Function.Name) {
		r.emitActivity("waiting_crew", FormatToolActivity(tc.Function.Name, argMap), tc.Function.Name)
		r.printToolAction(out, tc.Function.Name, argMap)
		return r.executeCrewTool(ctx, tc.Function.Name, rawArgs)
	}

	r.mu.RLock()
	agentType := r.agentType
	r.mu.RUnlock()

	hookIn := hooks.HookInput{
		ToolName:  tc.Function.Name,
		AgentType: agentType,
		ToolCall:  &hooks.ToolCall{Name: tc.Function.Name, Args: argMap},
	}
	if cmd, ok := argMap["command"].(string); ok {
		hookIn.Command = cmd
	}
	if fp, ok := argMap["path"].(string); ok {
		hookIn.FilePath = fp
	}

	// PreToolUse Gatekeeper (Hard runtime enforcement)
	preRaw, _ := r.hooks.Handle("PreToolUse", mustJSONReader(hookIn))
	var preOut hooks.HookOutput
	_ = json.Unmarshal([]byte(preRaw), &preOut)
	if preOut.Decision == "deny" {
		r.writef(out, "🛑 [Tether Guard Blocked %s (%s)] %s\n", tc.Function.Name, agentType, preOut.Reason)
		return "DENIED BY TETHER GUARD: " + preOut.Reason, true
	}

	if strings.HasPrefix(tc.Function.Name, "mcp_") {
		extTool, extMgr, ok := r.resolveFrozenExternalTool(tc.Function.Name)
		if !ok || extMgr == nil {
			return fmt.Sprintf("unknown or disabled external MCP tool: %s", tc.Function.Name), true
		}
		readOnlySemantic := extTool.ReadOnly
		if allowed, authErr := r.mcp.AuthorizeExternalTool(tc.Function.Name, extTool.ServerName, extTool.OriginalName, readOnlySemantic, json.RawMessage(rawArgs)); !allowed {
			r.writef(out, "🛑 [Tether Guard Blocked %s (%s)] %s\n", tc.Function.Name, agentType, authErr)
			return authErr, true
		}
		r.emitActivity("executing_tool", FormatToolActivity(tc.Function.Name, argMap), tc.Function.Name)
		r.printToolAction(out, tc.Function.Name, argMap)
		res, isErr := extMgr.CallTool(ctx, tc.Function.Name, argMap)
		_, _ = r.hooks.Handle("PostToolUse", mustJSONReader(hookIn))
		return res, isErr
	}

	if !isAllowedCoreRunnerTool(tc.Function.Name) {
		return fmt.Sprintf("DENIED BY TETHER GUARD: tool %q is not exposed to the agent", tc.Function.Name), true
	}

	r.emitActivity("executing_tool", FormatToolActivity(tc.Function.Name, argMap), tc.Function.Name)
	r.printToolAction(out, tc.Function.Name, argMap)
	res, isErr := r.mcp.CallTool(tc.Function.Name, json.RawMessage(tc.Function.Arguments))
	if tc.Function.Name == "edit_file" || tc.Function.Name == "write_file" {
		if isErr {
			r.writef(out, "  ✖ %s\n", res)
		} else {
			r.writef(out, "  ↳ %s\n", res)
		}
	}

	// PostToolUse Auditor
	_, _ = r.hooks.Handle("PostToolUse", mustJSONReader(hookIn))
	return res, isErr
}

func (r *Runner) resolveFrozenExternalTool(name string) (mcp.ExternalTool, *mcp.ClientManager, bool) {
	r.mu.RLock()
	mgr := r.extMCP
	hasFrozen := len(r.frozenTools) > 0
	extTool, ok := r.frozenExtTools[name]
	r.mu.RUnlock()
	if ok && mgr != nil {
		return extTool, mgr, true
	}
	if !hasFrozen && mgr != nil {
		if t, found := mgr.LookupTool(name); found {
			return t, mgr, true
		}
	}
	return mcp.ExternalTool{}, nil, false
}

func (r *Runner) printToolAction(out io.Writer, name string, args map[string]any) {
	// File writes are labelled explicitly. A diff printed here reflects a
	// change that is about to be applied automatically; it is a log, not a
	// request for consent.
	if out == nil {
		return
	}
	r.outMu.Lock()
	defer r.outMu.Unlock()
	switch name {
	case "edit_file":
		path, _ := args["path"].(string)
		target, _ := args["target"].(string)
		replacement, _ := args["replacement"].(string)
		fmt.Fprintf(out, "%s %s\n", ui.Dim("WRITE"), ui.Path(path))
		for _, line := range clipLines(target, 12) {
			fmt.Fprintf(out, "  %s\n", ui.DiffDel("- "+line))
		}
		for _, line := range clipLines(replacement, 12) {
			fmt.Fprintf(out, "  %s\n", ui.DiffAdd("+ "+line))
		}
	case "write_file":
		path, _ := args["path"].(string)
		content, _ := args["content"].(string)
		lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
		fmt.Fprintf(out, "%s %s %s\n",
			ui.Dim("WRITE"), ui.Path(path), ui.Dim(fmt.Sprintf("(%d lines)", len(lines))))
		for _, line := range clipLines(content, 8) {
			fmt.Fprintf(out, "  %s\n", ui.DiffAdd("+ "+line))
		}
	case "read_file":
		path, _ := args["path"].(string)
		if s, ok := args["start_line"].(float64); ok && s > 0 {
			e, _ := args["end_line"].(float64)
			fmt.Fprintf(out, "🔧 [read_file] %s (lines %.0f-%.0f)\n", path, s, e)
		} else {
			fmt.Fprintf(out, "🔧 [read_file] %s\n", path)
		}
	case "glob":
		pat, _ := args["pattern"].(string)
		p, _ := args["path"].(string)
		if p != "" && p != "." {
			fmt.Fprintf(out, "🔧 [glob] %s (in %s)\n", pat, p)
		} else {
			fmt.Fprintf(out, "🔧 [glob] %s\n", pat)
		}
	case "grep":
		pat, _ := args["pattern"].(string)
		if pat == "" {
			pat, _ = args["query"].(string)
		}
		p, _ := args["path"].(string)
		if p != "" && p != "." {
			fmt.Fprintf(out, "🔧 [grep] %q in %s\n", pat, p)
		} else {
			fmt.Fprintf(out, "🔧 [grep] %q\n", pat)
		}
	case "run_command":
		cmd, _ := args["command"].(string)
		fmt.Fprintf(out, "🔧 [run_command] $ %s\n", cmd)
	case "kb_search":
		q, _ := args["query"].(string)
		fmt.Fprintf(out, "🔧 [kb_search] %q\n", q)
	case "code_lookup":
		q, _ := args["query"].(string)
		fmt.Fprintf(out, "🔧 [code_lookup] %q\n", q)
	case "file_outline":
		p, _ := args["path"].(string)
		fmt.Fprintf(out, "🔧 [file_outline] %s\n", p)
	case "todo_manage":
		act, _ := args["action"].(string)
		d, _ := args["description"].(string)
		id, _ := args["id"].(float64)
		switch {
		case d != "":
			fmt.Fprintf(out, "🔧 [todo_manage] %s: %s\n", act, d)
		case id > 0:
			fmt.Fprintf(out, "🔧 [todo_manage] %s #%.0f\n", act, id)
		default:
			fmt.Fprintf(out, "🔧 [todo_manage] %s\n", act)
		}
	case "mode_set":
		m, _ := args["mode"].(string)
		fmt.Fprintf(out, "🔧 [mode_set] %s\n", m)
	case "decision_add":
		t, _ := args["topic"].(string)
		d, _ := args["decision"].(string)
		fmt.Fprintf(out, "🔧 [decision_add] [%s] %s\n", t, d)
	default:
		fmt.Fprintf(out, "🔧 [tool:%s]\n", name)
	}
}

func clipLines(s string, max int) []string {
	lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(s, "\r\n", "\n"), "\n"), "\n")
	if len(lines) > max {
		out := append([]string{}, lines[:max]...)
		return append(out, fmt.Sprintf("... (%d more lines)", len(lines)-max))
	}
	return lines
}

func isCapabilityMismatch(aerr *apiError) bool {
	if aerr == nil {
		return false
	}
	if aerr.StatusCode == 404 {
		return true
	}
	if aerr.StatusCode == 400 {
		low := strings.ToLower(aerr.Body)
		for _, cue := range []string{"model", "does not exist", "not found", "unsupported", "tool", "function", "reasoning_content"} {
			if strings.Contains(low, cue) {
				return true
			}
		}
	}
	return false
}

func (r *Runner) keyLabel(pool *KeyPool, keyID, fallbackProvider string) string {
	if pool != nil && keyID != "" {
		if cand, ok := pool.CandidateByID(keyID); ok {
			return cand.Entry.Label
		}
	}
	return fallbackProvider
}

const maxTransientBackoffBudget = 10 * time.Second

func (r *Runner) callAPIWithFailoverUsageID(ctx context.Context, usageID string, messages []chatMessage, tools []openAITool, out io.Writer, onDelta func(kind, text string)) (chatMessage, string, error) {
	return r.callAPIWithFailoverOptions(ctx, usageID, messages, tools, false, out, onDelta)
}

func (r *Runner) callAPIWithFailoverOptions(ctx context.Context, usageID string, messages []chatMessage, tools []openAITool, toolChoiceNone bool, out io.Writer, onDelta func(kind, text string)) (chatMessage, string, error) {
	pool := r.KeyPool()
	gate := r.KeyGate()
	maxAttempts := 4
	if pool != nil && pool.Len()+3 > maxAttempts {
		maxAttempts = pool.Len() + 3
	}

	var lastErr error
	var backoffUsed time.Duration
	transientRetry := 0
	triedCrossProvider := false

	for attempt := 0; attempt < maxAttempts; attempt++ {
		if ctx.Err() != nil {
			if lastErr != nil {
				return chatMessage{}, "", lastErr
			}
			return chatMessage{}, "", ctx.Err()
		}

		snap := r.snapshotCallConfig()
		reqMsgs := SanitizeMessages(messages, SanitizeOptions{
			TargetProvider: snap.provider,
			TargetModel:    snap.model,
		})

		curKeyID := snap.pinnedKeyID
		curLabel := r.keyLabel(pool, curKeyID, snap.provider)

		release := func() {}
		if gate != nil {
			if pool != nil {
				if cd := pool.CooldownRemaining(curKeyID); cd > 0 {
					r.emitActivity("waiting_key", fmt.Sprintf("Waiting for %s key cooldown (%ds)…", snap.provider, int(cd.Seconds())+1), "")
				}
			}
			rel, _, gateErr := gate.Acquire(ctx, curKeyID, snap.provider, pool)
			if gateErr != nil {
				if lastErr != nil {
					return chatMessage{}, "", lastErr
				}
				return chatMessage{}, "", gateErr
			}
			release = rel
		}

		r.emitActivityMeta(dispatchActivityMeta{
			Provider:     snap.provider,
			Model:        snap.model,
			MessageCount: len(reqMsgs),
			EstTokens:    EstimateMessagesTokens(reqMsgs),
			Channel:      "chat",
		})
		callStart := time.Now()
		msg, finishReason, usage, err := r.callAPIWithOptions(ctx, snap, reqMsgs, tools, toolChoiceNone, onDelta)
		release()

		if err == nil {
			if usage.ttft <= 0 {
				usage.ttft = time.Since(callStart)
			}
			r.recordCallUsageWithMeta(usageID, snap, curKeyID, reqMsgs, tools, usage)
			if pool != nil && curKeyID != "" {
				pool.RecordSuccess(curKeyID, snap.provider, curLabel, usage.ttft, usage.cacheHit, usage.cacheMiss)
			}
			return msg, finishReason, nil
		}
		lastErr = err

		if ctx.Err() != nil {
			return chatMessage{}, "", err
		}

		var aerr *apiError
		if !errors.As(err, &aerr) {
			return chatMessage{}, "", err
		}

		if pool != nil && curKeyID != "" {
			pool.RecordError(curKeyID, snap.provider, curLabel)
		}

		isTransient := aerr.IdleTimeout || aerr.StatusCode == 429 || aerr.StatusCode == 503 || aerr.StatusCode == 502 || aerr.StatusCode == 504
		isAuthQuota := aerr.StatusCode == 401 || aerr.StatusCode == 402 || aerr.StatusCode == 403
		isCapErr := isCapabilityMismatch(aerr)

		if !isTransient && !isAuthQuota && !isCapErr {
			return chatMessage{}, "", err
		}

		if pool == nil || pool.Len() == 0 {
			if aerr.IdleTimeout && attempt < maxAttempts-1 {
				r.emitNotice("stream.retry_reset", aerr.Error(), out, onDelta)
				continue
			}
			return chatMessage{}, "", err
		}

		switch {
		case isTransient:
			cd := aerr.RetryAfter
			if cd <= 0 {
				cd = pool.CooldownDefault()
			}
			pool.MarkCooldown(curKeyID, cd)
			if gate != nil {
				gate.NoteRateLimit(curKeyID, cd)
			}

			// Stage 1: Strictly prefer another healthy key on the SAME provider so
			// server-side KV prompt-cache prefixes remain intact.
			if next, ok := pool.SelectSameProviderFailoverKey(curKeyID, snap.provider, snap.model); ok && next.Entry.ID != curKeyID {
				r.emitNotice("stream.retry_reset", fmt.Sprintf("%s (retrying on %s/%s)", aerr.Error(), next.Provider, next.Entry.ID), out, onDelta)
				r.applyKeyCandidate(next, true)
				r.emitNotice("keys.switched", fmt.Sprintf("%s:%s -> %s:%s (transient %d)", snap.provider, curKeyID, next.Provider, next.Entry.ID, aerr.StatusCode), out, onDelta)
				continue
			}

			// Stage 2: Bounded backoff on the same key/provider instead of discarding
			// KV-cache via premature cross-provider switching.
			if attempt < maxAttempts-1 && backoffUsed < maxTransientBackoffBudget {
				waitDur := cd
				if aerr.RetryAfter <= 0 {
					base := pool.CooldownDefault()
					if base <= 0 {
						base = time.Second
					}
					waitDur = base << min(transientRetry, 2)
				}
				if waitDur > 4*time.Second {
					waitDur = 4 * time.Second
				}
				remBudget := maxTransientBackoffBudget - backoffUsed
				if waitDur > remBudget {
					waitDur = remBudget
				}
				// Add small deterministic jitter (up to ~12%) to break synchronized retries across workspaces.
				if waitDur >= 8*time.Millisecond {
					jitter := time.Duration(time.Now().UnixNano() % int64(waitDur/8+1))
					if backoffUsed+waitDur+jitter <= maxTransientBackoffBudget {
						waitDur += jitter
					}
				}
				backoffUsed += waitDur
				transientRetry++
				r.emitNotice("stream.retry_reset", fmt.Sprintf("%s (same-provider backoff %s)", aerr.Error(), waitDur.Round(time.Millisecond)), out, onDelta)
				timer := time.NewTimer(waitDur)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return chatMessage{}, "", ctx.Err()
				}
				continue
			}

			// Stage 3: Opt-in non-sticky cross-provider fallback only after backoff budget is exhausted.
			if snap.allowCrossProviderOn429 && !triedCrossProvider && attempt < maxAttempts-1 {
				if next, ok := pool.SelectCrossProviderFailoverKeyNonSticky(curKeyID, snap.provider, snap.model); ok && next.Entry.ID != curKeyID {
					triedCrossProvider = true
					r.emitNotice("stream.retry_reset", fmt.Sprintf("%s (backoff exhausted; temporary fallback %s/%s)", aerr.Error(), next.Provider, next.Entry.ID), out, onDelta)
					r.applyKeyCandidateWithPin(next, true, false)
					r.emitNotice("keys.switched", fmt.Sprintf("%s:%s -> %s:%s (transient %d fallback)", snap.provider, curKeyID, next.Provider, next.Entry.ID, aerr.StatusCode), out, onDelta)
					continue
				}
			}
			return chatMessage{}, "", err

		case isAuthQuota:
			pool.MarkUnhealthy(curKeyID, aerr.StatusCode, aerr.Error())
			next, ok := pool.SelectFailoverKey(curKeyID, snap.provider, snap.model, true)
			if !ok || next.Entry.ID == curKeyID {
				return chatMessage{}, "", err
			}
			if onDelta != nil {
				r.emitNotice("stream.retry_reset", fmt.Sprintf("resetting stream after HTTP %d on %s", aerr.StatusCode, curKeyID), out, onDelta)
			}
			r.applyKeyCandidate(next, true)
			r.emitNotice("keys.switched", fmt.Sprintf("%s:%s -> %s:%s (HTTP %d)", snap.provider, curKeyID, next.Provider, next.Entry.ID, aerr.StatusCode), out, onDelta)
			continue

		case isCapErr:
			pool.MarkCapabilityFailure(curKeyID, snap.model, aerr.Error())
			next, ok := pool.SelectFailoverKey(curKeyID, snap.provider, snap.model, true)
			if !ok || next.Entry.ID == curKeyID {
				return chatMessage{}, "", err
			}
			if onDelta != nil {
				r.emitNotice("stream.retry_reset", fmt.Sprintf("resetting stream after HTTP %d capability mismatch", aerr.StatusCode), out, onDelta)
			}
			r.applyKeyCandidate(next, true)
			r.emitNotice("keys.switched", fmt.Sprintf("%s:%s -> %s:%s (HTTP %d model=%s)", snap.provider, curKeyID, next.Provider, next.Entry.ID, aerr.StatusCode, snap.model), out, onDelta)
			continue
		}
	}

	return chatMessage{}, "", lastErr
}

func (r *Runner) prepareChatPayload(snap callSnapshot, messages []chatMessage, tools []openAITool, maxTokensOverride int, stream bool) (string, map[string]any) {
	return r.prepareChatPayloadWithOptions(snap, messages, tools, false, maxTokensOverride, stream)
}

func (r *Runner) prepareChatPayloadWithOptions(snap callSnapshot, messages []chatMessage, tools []openAITool, toolChoiceNone bool, maxTokensOverride int, stream bool) (string, map[string]any) {
	useCacheCtrl := SupportsCacheControl(snap.provider, snap.baseURL, snap.model)
	payload := map[string]any{
		"model":    snap.model,
		"messages": buildWireMessagesWithTTL(messages, useCacheCtrl, snap.anthropicCacheTTL),
	}
	if SupportsPromptCacheKey(snap.provider, snap.baseURL) {
		if ck := BuildPromptCacheKey(snap.workspace, snap.threadID); ck != "" {
			payload["prompt_cache_key"] = ck
		}
	}
	// DeepSeek API spec: omit "tools" completely when empty (sending "tools": null or [] is discouraged)
	if len(tools) > 0 {
		payload["tools"] = tools
		if toolChoiceNone {
			payload["tool_choice"] = "none"
		}
	}

	targetURL := snap.baseURL
	if len(messages) > 0 && messages[len(messages)-1].Prefix && targetURL == "https://api.deepseek.com/chat/completions" {
		targetURL = "https://api.deepseek.com/beta/chat/completions"
	}

	// DeepSeek API Parameter Optimization:
	// - In Thinking Mode (deepseek-reasoner), temperature/top_p/penalties are unsupported and ignored,
	//   while max_tokens should be generous (8192) so CoT + tool call JSON never truncates.
	// - In Non-Thinking Mode (deepseek-chat), temperature=0.0 is recommended by DeepSeek for
	//   deterministic coding & function calling.
	modelLower := strings.ToLower(snap.model)
	isReasoner := strings.Contains(modelLower, "reasoner") || strings.Contains(modelLower, "r1")
	if strings.EqualFold(snap.provider, "deepseek") {
		if isReasoner {
			payload["max_tokens"] = 8192
		} else {
			payload["temperature"] = 0.0
			payload["max_tokens"] = 4096
		}
	}
	if maxTokensOverride > 0 {
		payload["max_tokens"] = maxTokensOverride
	}
	if stream {
		payload["stream"] = true
		payload["stream_options"] = map[string]any{"include_usage": true}
	} else if maxTokensOverride > 0 {
		payload["stream"] = false
	}
	return targetURL, payload
}

func (r *Runner) callAPI(ctx context.Context, snap callSnapshot, messages []chatMessage, tools []openAITool, onDelta func(kind, text string)) (chatMessage, string, apiUsage, error) {
	return r.callAPIWithOptions(ctx, snap, messages, tools, false, onDelta)
}

func (r *Runner) callAPIWithOptions(ctx context.Context, snap callSnapshot, messages []chatMessage, tools []openAITool, toolChoiceNone bool, onDelta func(kind, text string)) (chatMessage, string, apiUsage, error) {
	targetURL, payload := r.prepareChatPayloadWithOptions(snap, messages, tools, toolChoiceNone, 0, onDelta != nil)
	if onDelta != nil {
		return r.streamRequest(ctx, snap, targetURL, payload, onDelta)
	}

	reqStart := time.Now()
	resp, err := r.doPostJSON(ctx, snap, targetURL, payload, false)
	if err != nil {
		return chatMessage{}, "", apiUsage{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return chatMessage{}, "", apiUsage{}, readAPIError(resp)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPICompletionBytes))
	if err != nil {
		return chatMessage{}, "", apiUsage{}, fmt.Errorf("read API response: %w", err)
	}
	msg, finishReason, usage, perr := parseBufferedCompletion(body, nil)
	usage.ttft = time.Since(reqStart)
	return msg, finishReason, usage, perr
}

// WarmCache sends a bounded 1-token prefix keepalive exclusively for the Main Rank #1 key,
// auto-disabling on HTTP 429 or user inactivity exceeding WarmCacheIdleMax (default 10m).
func (r *Runner) WarmCache(ctx context.Context) (bool, error) {
	r.mu.RLock()
	agentType := r.agentType
	ws := ""
	if r.engine != nil {
		ws = r.engine.Workspace
	}
	snap := callSnapshot{
		provider:          r.cfg.Provider,
		baseURL:           r.cfg.BaseURL,
		apiKey:            r.cfg.APIKey,
		model:             r.cfg.Model,
		pinnedKeyID:       r.pinnedKeyID,
		idleTimeout:       r.cfg.StreamIdleTimeout,
		anthropicCacheTTL: r.cfg.AnthropicCacheTTL,
		workspace:         ws,
		threadID:          r.threadID,
	}
	lastAct := r.lastUserActivity
	maxPings := r.cfg.WarmCacheMaxPings
	idleMax := r.cfg.WarmCacheIdleMax
	pool := r.keyPool
	gate := r.keyGate
	var msgs []chatMessage
	if len(r.history) >= 2 {
		end := min(len(r.history), 4)
		// Ensure prefix never ends on an unmatched assistant tool_call message.
		for end > 2 && r.history[end-1].Role == "assistant" && len(r.history[end-1].ToolCalls) > 0 {
			end--
		}
		msgs = append([]chatMessage(nil), r.history[:end]...)
		if len(msgs) > 0 && msgs[len(msgs)-1].Role != "user" {
			msgs = append(msgs, chatMessage{Role: "user", Content: "."})
		}
	} else {
		msgs = []chatMessage{
			{Role: "system", Content: "Tether warm cache keepalive."},
			{Role: "user", Content: "ping"},
		}
	}
	warmTools := append([]openAITool(nil), r.frozenTools...)
	r.mu.RUnlock()

	if agentType != "main" {
		return false, nil
	}
	if maxPings <= 0 {
		maxPings = defaultWarmCacheMaxPings
	}
	if idleMax <= 0 {
		idleMax = defaultWarmCacheIdleMax
	}

	warmSnap := snap
	if pool != nil && pool.Len() > 0 {
		rank1, ok := pool.Rank1Candidate(snap.provider, snap.model)
		if !ok {
			return false, nil
		}
		if snap.pinnedKeyID != "" && rank1.Entry.ID != snap.pinnedKeyID {
			return false, nil
		}
		warmSnap.provider = rank1.Provider
		warmSnap.apiKey = rank1.Entry.APIKey
		if u := rank1.EffectiveBaseURL(); u != "" {
			warmSnap.baseURL = u
		}
		if m := rank1.EffectiveModel(); m != "" && (rank1.Entry.Model != "" || warmSnap.model == "") {
			warmSnap.model = m
		}
	}

	if !strings.EqualFold(warmSnap.provider, "ollama") && strings.TrimSpace(warmSnap.apiKey) == "" {
		return false, nil
	}

	if gate != nil && gate.RecentGlobalRateLimit(5*time.Minute) {
		return false, nil
	}

	r.warmCacheMu.Lock()
	if r.warmCacheDisabled || r.warmCachePings >= maxPings {
		r.warmCacheMu.Unlock()
		return false, nil
	}
	if !lastAct.IsZero() && time.Since(lastAct) > idleMax {
		r.warmCacheDisabled = true
		r.warmCacheMu.Unlock()
		return false, nil
	}
	r.warmCachePings++
	r.warmCacheMu.Unlock()

	msgs = SanitizeMessages(msgs, SanitizeOptions{TargetProvider: warmSnap.provider, TargetModel: warmSnap.model})
	targetURL, payload := r.prepareChatPayload(warmSnap, msgs, warmTools, 1, false)
	resp, err := r.doPostJSON(ctx, warmSnap, targetURL, payload, false)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16*1024))

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusPaymentRequired || resp.StatusCode == http.StatusForbidden {
		r.warmCacheMu.Lock()
		r.warmCacheDisabled = true
		r.warmCacheMu.Unlock()
		retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
		if resp.StatusCode == http.StatusTooManyRequests && gate != nil {
			gate.NoteRateLimit(warmSnap.pinnedKeyID, retryAfter)
		}
		return false, &apiError{
			StatusCode: resp.StatusCode,
			RetryAfter: retryAfter,
			Err:        fmt.Errorf("warm_cache disabled after HTTP %d", resp.StatusCode),
		}
	}
	if resp.StatusCode >= 400 {
		return false, fmt.Errorf("warm_cache HTTP %d", resp.StatusCode)
	}
	return true, nil
}

// StartWarmCacheLoop periodically runs WarmCache (default 295s) until stopped, disabled, or ctx ends.
func (r *Runner) StartWarmCacheLoop(ctx context.Context) (stop func()) {
	r.mu.RLock()
	interval := r.cfg.WarmCacheInterval
	maxPings := r.cfg.WarmCacheMaxPings
	r.mu.RUnlock()
	if interval <= 0 {
		interval = defaultWarmCacheInterval
	}
	if maxPings <= 0 {
		maxPings = defaultWarmCacheMaxPings
	}
	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
				_, _ = r.WarmCache(loopCtx)
				r.warmCacheMu.Lock()
				disabled := r.warmCacheDisabled || r.warmCachePings >= maxPings
				r.warmCacheMu.Unlock()
				if disabled {
					return
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func mustJSONReader(v any) io.Reader {
	b, _ := json.Marshal(v)
	return bytes.NewReader(b)
}

// RunInteractive starts an Aider/Claude-Code style interactive REPL session
func (r *Runner) RunInteractive(ctx context.Context, in io.Reader) error {
	scanner := bufio.NewScanner(in)
	out := r.outWriter()

	stopWarm := r.StartWarmCacheLoop(ctx)
	defer stopWarm()
	defer r.CloseAllCrews()

	// Connect the approval gate to this terminal. Without it a blocked write is
	// only a message to the model, and the user is never asked. Hook and
	// JSON-RPC entry points never reach this line, so they keep the
	// refuse-with-instructions behaviour.
	r.mcp.SetAutoApprovePolicy(r.DefaultAutoApprovePolicy())
	r.mcp.SetAskPolicy(newAsker(out, scanner))

	snap := r.snapshotCallConfig()
	fmt.Fprintf(out, "⚓ Tether Interactive Agent (%s / %s | mode: %s)\n", snap.provider, snap.model, r.engine.GetMode())
	// Derived from the registry, not typed by hand. The hand-written line that
	// used to sit here had already drifted: it advertised /plan, /code, /model,
	// /provider, /key, /status and /exit, and omitted /quit, /clear and /undo,
	// all of which the REPL handled.
	fmt.Fprintf(out, "Commands: %s\n", commandNameList())
	fmt.Fprintf(out, "Type %s for the menu, %s for the full table.\n\n", ui.Dim("/"), ui.Dim("/help"))

	if snap.provider != "ollama" && snap.apiKey == "" {
		fmt.Fprintf(out, "🔑 Enter %s API Key (saved to ~/.config/tether/credentials.json): ", snap.provider)
		if scanner.Scan() {
			key := strings.TrimSpace(scanner.Text())
			if key != "" {
				_ = r.SaveProviderKey(key)
				fmt.Fprintf(out, "✓ API key saved.\n\n")
			}
		}
	}

	for {
		cur := r.snapshotCallConfig()
		fmt.Fprintf(out, "[%s:%s]> ", cur.model, r.engine.GetMode())
		if !scanner.Scan() {
			fmt.Fprintln(out)
			return nil
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		if strings.HasPrefix(line, "/") {
			// A bare "/" opens the command menu instead of being an unknown
			// command: users type "/" to look things up, and answering that
			// with "unknown command" teaches them nothing. Picking a number
			// runs the command through the same registry as typing its name,
			// so the two paths cannot diverge.
			if line == "/" {
				if chosen, ok := chooseCommand(out, scanner); ok {
					line = "/" + chosen
				} else {
					continue
				}
			}

			done, known := dispatchCommand(r, line)
			if done {
				return nil
			}
			if !known {
				fmt.Fprintf(out, "✖ unknown command %q. Type / for the menu, or /help.\n", strings.Fields(line)[0])
			}
			continue
		}

		// Print the answer first, then the mark that closes it. On failure the
		// error is the answer, and the mark still follows so the outcome is
		// never left implicit.
		res := runTurn(r, ctx, line)
		if res.panicMsg != nil {
			fmt.Fprintf(out, "✖ panic: %v\n", res.panicMsg)
		}
		var se *StuckError
		if errors.As(res.err, &se) && se.Resumable {
			fmt.Fprintf(out, "⏸ %s\n", ui.Warn(se.Error()))
			if se.Hint != "" {
				fmt.Fprintf(out, "   %s\n", ui.Dim(se.Hint))
			}
		} else if res.err != nil {
			fmt.Fprintf(out, "✖ %v\n", res.err)
		} else {
			fmt.Fprintf(out, "\n%s\n", res.answer)
		}
		fmt.Fprintf(out, "%s\n\n", DoneRule(res.outcome, res.elapsed))
	}
}

// compactMessagesWithLimits implements surgical turn-aware context management:
//   - Keeps system prompt (idx 0), user prompt (idx 1), and the last keepAssistantTurns full turns
//     (including all parallel tool responses in those turns) at 100% fidelity.
//   - For older turns outside the active window: strips stale reasoning_content and compacts
//     large tool outputs (>maxStaleToolRunes) using UTF-8 rune-safe head+tail summarization.
func compactMessagesWithLimits(messages []chatMessage, keepAssistantTurns, maxStaleToolRunes int) []chatMessage {

	cutoff := len(messages)
	turnsSeen := 0
	for i := len(messages) - 1; i >= 2; i-- {
		if messages[i].Role == "assistant" {
			turnsSeen++
			if turnsSeen == keepAssistantTurns {
				cutoff = i
				break
			}
		}
	}
	if turnsSeen < keepAssistantTurns || cutoff <= 2 {
		return messages
	}

	out := make([]chatMessage, len(messages))
	copy(out, messages)

	// Find the index of the latest user turn. Per DeepSeek API specification for
	// Thinking Mode + Tool Calls, every assistant message with tool_calls inside
	// the active user turn MUST retain its reasoning_content, whereas older
	// completed user turns (or non-tool assistant messages outside the window)
	// should have reasoning_content stripped.
	lastUserIdx := 1
	for i := len(out) - 1; i >= 1; i-- {
		if out[i].Role == "user" {
			lastUserIdx = i
			break
		}
	}

	for i := 2; i < cutoff; i++ {
		if out[i].Role == "assistant" && out[i].ReasoningContent != "" {
			if i < lastUserIdx || len(out[i].ToolCalls) == 0 {
				out[i].ReasoningContent = ""
			}
		}
		if out[i].Role == "tool" && !strings.Contains(out[i].Content, "[compacted ") {
			runes := []rune(out[i].Content)
			if len(runes) > maxStaleToolRunes {
				omitted := len(runes) - 600
				out[i].Content = fmt.Sprintf(
					"%s\n... [compacted %d chars of stale tool output by Tether Context Manager] ...\n%s",
					string(runes[:300]),
					omitted,
					string(runes[len(runes)-300:]),
				)
			}
		}
	}
	return out
}
