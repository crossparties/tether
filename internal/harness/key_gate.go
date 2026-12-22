package harness

import (
	"context"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultMaxInFlightPerKey limits simultaneous active LLM requests per API key
	// across parallel workspaces, Crew sub-sessions, and /btw side-chats to prevent
	// self-inflicted HTTP 429 bursts.
	DefaultMaxInFlightPerKey = 2

	// DefaultMaxInFlightOllama defaults local Ollama models to 1 concurrent request
	// unless the user explicitly configures a higher concurrency limit.
	DefaultMaxInFlightOllama = 1
)

type keySemaphore struct {
	limit int
	ch    chan struct{}
}

// KeyGate coordinates per-key in-flight concurrency and shared transient cooldowns
// across all workspaces, Crew workers, and /btw requests inside one Tether process.
type KeyGate struct {
	mu            sync.Mutex
	maxInFlight   int
	explicitLimit bool
	sems          map[string]*keySemaphore
	cooldowns     map[string]time.Time
	lastGlobal429 time.Time
}

// NewKeyGate constructs a KeyGate with the given per-key in-flight limit.
// Values <= 0 use DefaultMaxInFlightPerKey (and DefaultMaxInFlightOllama for ollama).
func NewKeyGate(maxInFlight int) *KeyGate {
	limit := DefaultMaxInFlightPerKey
	explicit := false
	if maxInFlight > 0 {
		limit = maxInFlight
		explicit = true
	}
	return &KeyGate{
		maxInFlight:   limit,
		explicitLimit: explicit,
		sems:          make(map[string]*keySemaphore),
		cooldowns:     make(map[string]time.Time),
	}
}

// MaxInFlight returns the configured default per-key concurrency limit.
func (g *KeyGate) MaxInFlight() int {
	if g == nil {
		return DefaultMaxInFlightPerKey
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.maxInFlight
}

// SetMaxInFlight updates the per-key concurrency limit for subsequent acquisitions.
func (g *KeyGate) SetMaxInFlight(n int) {
	if g == nil || n <= 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.maxInFlight = n
	g.explicitLimit = true
}

func (g *KeyGate) limitForProviderLocked(provider string) int {
	if !g.explicitLimit && strings.EqualFold(strings.TrimSpace(provider), "ollama") {
		return DefaultMaxInFlightOllama
	}
	if g.maxInFlight <= 0 {
		return DefaultMaxInFlightPerKey
	}
	return g.maxInFlight
}

func (g *KeyGate) gateKey(keyID, provider string) string {
	if id := strings.TrimSpace(keyID); id != "" {
		return id
	}
	if p := strings.ToLower(strings.TrimSpace(provider)); p != "" {
		return "provider:" + p
	}
	return "default"
}

func (g *KeyGate) semaphoreForLocked(key, provider string) *keySemaphore {
	want := g.limitForProviderLocked(provider)
	if sem, ok := g.sems[key]; ok {
		// Only replace an idle semaphore when limit changed so active releases
		// always drain the exact channel they acquired from.
		if sem.limit == want || len(sem.ch) > 0 {
			return sem
		}
	}
	sem := &keySemaphore{
		limit: want,
		ch:    make(chan struct{}, want),
	}
	g.sems[key] = sem
	return sem
}

// NoteRateLimit records a transient rate-limit cooldown for keyID and updates the
// global 429 timestamp so background WarmCache keepalives pause automatically.
func (g *KeyGate) NoteRateLimit(keyID string, d time.Duration) {
	if g == nil {
		return
	}
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lastGlobal429 = now
	if id := strings.TrimSpace(keyID); id != "" && d > 0 {
		until := now.Add(d)
		if prev, ok := g.cooldowns[id]; !ok || until.After(prev) {
			g.cooldowns[id] = until
		}
	}
}

// CooldownRemaining returns the active in-memory cooldown duration for keyID.
func (g *KeyGate) CooldownRemaining(keyID string) time.Duration {
	if g == nil || strings.TrimSpace(keyID) == "" {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	until, ok := g.cooldowns[keyID]
	if !ok {
		return 0
	}
	rem := time.Until(until)
	if rem <= 0 {
		delete(g.cooldowns, keyID)
		return 0
	}
	return rem
}

// RecentGlobalRateLimit reports whether any workspace observed an HTTP 429
// within the given window.
func (g *KeyGate) RecentGlobalRateLimit(within time.Duration) bool {
	if g == nil || within <= 0 {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.lastGlobal429.IsZero() {
		return false
	}
	return time.Since(g.lastGlobal429) < within
}

// InFlight returns the number of currently active requests gated under keyID/provider.
func (g *KeyGate) InFlight(keyID, provider string) int {
	if g == nil {
		return 0
	}
	key := g.gateKey(keyID, provider)
	g.mu.Lock()
	sem := g.sems[key]
	g.mu.Unlock()
	if sem == nil {
		return 0
	}
	return len(sem.ch)
}

// Acquire waits for any active cooldown (in-memory or disk-synced via pool) to clear,
// then acquires a per-key concurrency slot. Callers MUST invoke the returned release
// function as soon as the HTTP request finishes (before any retry sleep).
func (g *KeyGate) Acquire(ctx context.Context, keyID, provider string, pool *KeyPool) (func(), time.Duration, error) {
	if g == nil {
		return func() {}, 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	start := time.Now()
	key := g.gateKey(keyID, provider)

	// Wait out any active cooldown before occupying a concurrency slot.
	for {
		rem := g.CooldownRemaining(keyID)
		if pool != nil && keyID != "" {
			if pRem := pool.CooldownRemaining(keyID); pRem > rem {
				rem = pRem
			}
		}
		if rem <= 0 {
			break
		}
		// Bound wait per check so external cooldown updates or cancellations respond promptly.
		sleepDur := rem
		if sleepDur > maxRetryAfterHonored {
			sleepDur = maxRetryAfterHonored
		}
		timer := time.NewTimer(sleepDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, time.Since(start), ctx.Err()
		case <-timer.C:
		}
	}

	g.mu.Lock()
	sem := g.semaphoreForLocked(key, provider)
	ch := sem.ch
	g.mu.Unlock()

	select {
	case ch <- struct{}{}:
		var once sync.Once
		release := func() {
			once.Do(func() {
				<-ch
			})
		}
		return release, time.Since(start), nil
	case <-ctx.Done():
		return nil, time.Since(start), ctx.Err()
	}
}
