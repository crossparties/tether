package webui

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crossparties/tether/internal/core"
	"github.com/crossparties/tether/internal/harness"
	"github.com/crossparties/tether/internal/mcp"
	"github.com/crossparties/tether/internal/snapshot"
)

//go:embed all:dist
var distFS embed.FS

// Config configures the local Tether web server.
type Config struct {
	Engine            *core.Engine
	Runner            *harness.Runner
	RunnerConfig      harness.Config
	Port              int
	Version           string
	MaxWarmWorkspaces int
	MaxInFlightPerKey int
	WarmCacheEnabled  bool
	WarmSweepInterval time.Duration
}

type approvalReply struct {
	verdict mcp.Verdict
	reason  string
	ok      bool
}

type pendingApproval struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	Tool        string `json:"tool"`
	Path        string `json:"path,omitempty"`
	Command     string `json:"command,omitempty"`
	Label       string `json:"label"`
	Preview     string `json:"preview,omitempty"`
	FullPreview string `json:"full_preview,omitempty"`
	ScopeHint   string `json:"scope_hint,omitempty"`
	Risk        string `json:"risk,omitempty"`
	Reason      string `json:"reason,omitempty"`
	ForceAsk    bool   `json:"force_ask,omitempty"`
	ActorID     string `json:"actor_id,omitempty"`
	ActorName   string `json:"actor_name,omitempty"`
	BatchID     string `json:"batch_id,omitempty"`
	BatchIndex  int    `json:"batch_index,omitempty"`
	BatchTotal  int    `json:"batch_total,omitempty"`
	CreatedAt   string `json:"created_at,omitempty"`
	replyCh     chan approvalReply
}

// Server hosts Tether's local HTTP REST API, multiplexed SSE stream,
// pure-Go PTY WebSocket, sandboxed preview endpoint, and embedded Svelte 5 UI.
type Server struct {
	lifecycleMu sync.Mutex

	slotsMu       sync.RWMutex
	slots         map[string]*WorkspaceSlot
	defaultSlotID string
	maxWarmSlots  int

	baseRunnerCfg harness.Config
	keyGate       *harness.KeyGate
	version       string

	hub *EventHub

	authMu         sync.Mutex
	bootstrapToken string
	bootstrapUsed  bool
	sessions       map[string]*sessionState
	boundPort      int

	approvalSeq atomic.Int64

	warmCacheEnabled atomic.Bool
	warmStop         func()

	mux        *http.ServeMux
	handler    http.Handler
	httpServer *http.Server

	listenMu sync.Mutex
	listener net.Listener
	addr     string

	shutdownOnce sync.Once
	shutdownCh   chan struct{}
}

// NewServer constructs a local-only Web UI Server bound to 127.0.0.1.
func NewServer(cfg Config) (*Server, error) {
	if cfg.Engine == nil {
		return nil, fmt.Errorf("webui server requires an active core.Engine")
	}
	if cfg.Port < 0 || cfg.Port > 65535 {
		return nil, fmt.Errorf("invalid port %d", cfg.Port)
	}
	tok, err := randomHexToken(32)
	if err != nil {
		return nil, fmt.Errorf("generate bootstrap token: %w", err)
	}
	ver := strings.TrimSpace(cfg.Version)
	if ver == "" {
		ver = core.AppVersion
	}

	maxWarm := cfg.MaxWarmWorkspaces
	if maxWarm <= 0 {
		maxWarm = DefaultMaxWarmWorkspaces
	}
	if maxWarm > maxAllowedWarmWorkspaces {
		maxWarm = maxAllowedWarmWorkspaces
	}

	gate := cfg.RunnerConfig.SharedKeyGate
	if gate == nil {
		maxInFlight := cfg.MaxInFlightPerKey
		if maxInFlight <= 0 {
			maxInFlight = cfg.RunnerConfig.MaxInFlightPerKey
		}
		gate = harness.NewKeyGate(maxInFlight)
	}

	baseCfg := cfg.RunnerConfig
	baseCfg.SharedKeyGate = gate
	if strings.TrimSpace(baseCfg.Version) == "" {
		baseCfg.Version = ver
	}
	if strings.TrimSpace(baseCfg.Runtime) == "" {
		baseCfg.Runtime = "web"
	}

	run := cfg.Runner
	if run == nil {
		run = harness.NewRunner(cfg.Engine, baseCfg)
	} else {
		run.SetKeyGate(gate)
	}

	initialSlot := newWorkspaceSlot(cfg.Engine, run, mcp.NewClientRegistry(cfg.Engine.Workspace), false)

	s := &Server{
		slots:          map[string]*WorkspaceSlot{initialSlot.ID: initialSlot},
		defaultSlotID:  initialSlot.ID,
		maxWarmSlots:   maxWarm,
		baseRunnerCfg:  baseCfg,
		keyGate:        gate,
		version:        ver,
		hub:            NewEventHub(sseRingCapacity),
		bootstrapToken: tok,
		sessions:       make(map[string]*sessionState),
		boundPort:      cfg.Port,
		shutdownCh:     make(chan struct{}),
	}
	s.warmCacheEnabled.Store(cfg.WarmCacheEnabled)

	initialSlot.bindRunner(s)
	// Lazy non-blocking retention prune for .tether/telemetry.db (never runs in `tether hook`).
	if cfg.Engine != nil {
		go func(e *core.Engine) {
			_, _ = e.PruneTelemetry(core.DefaultTelemetryRetentionDays, core.DefaultTelemetryMaxRowsPerThread)
		}(cfg.Engine)
	}
	s.warmStop = s.startWarmCacheScheduler(cfg.WarmSweepInterval)
	s.mux = s.buildMux()
	s.handler = s.authMiddleware(s.mux)
	return s, nil
}

// Handler returns the complete auth-wrapped http.Handler (useful for httptest.Server).
func (s *Server) Handler() http.Handler {
	return s.handler
}

// Addr returns the bound "127.0.0.1:<port>" address once Listen/Start has run.
func (s *Server) Addr() string {
	s.listenMu.Lock()
	defer s.listenMu.Unlock()
	return s.addr
}

// Listen binds exclusively to 127.0.0.1:<port> without blocking.
func (s *Server) Listen() (string, error) {
	s.listenMu.Lock()
	defer s.listenMu.Unlock()
	if s.listener != nil {
		return s.addr, nil
	}

	s.authMu.Lock()
	port := s.boundPort
	s.authMu.Unlock()

	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return "", err
	}
	s.listener = ln
	s.addr = ln.Addr().String()
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
		s.authMu.Lock()
		s.boundPort = tcpAddr.Port
		s.authMu.Unlock()
	}
	return s.addr, nil
}

// Serve accepts HTTP connections on the bound loopback listener until Shutdown.
func (s *Server) Serve() error {
	if _, err := s.Listen(); err != nil {
		return err
	}
	s.listenMu.Lock()
	ln := s.listener
	srv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	s.httpServer = srv
	s.listenMu.Unlock()

	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown gracefully terminates HTTP serving, SSE clients, active turns, pending
// approvals, and active PTY WebSockets.
func (s *Server) Shutdown(ctx context.Context) error {
	s.shutdownOnce.Do(func() {
		close(s.shutdownCh)
	})
	if s.warmStop != nil {
		s.warmStop()
	}

	s.slotsMu.RLock()
	allSlots := make([]*WorkspaceSlot, 0, len(s.slots))
	for _, sl := range s.slots {
		allSlots = append(allSlots, sl)
	}
	s.slotsMu.RUnlock()

	for _, sl := range allSlots {
		sl.abortPendingApprovals(s, "server shutting down")
	}

	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()

	var wg sync.WaitGroup
	for _, sl := range allSlots {
		wg.Add(1)
		go func(slot *WorkspaceSlot) {
			defer wg.Done()
			slot.close(s, "server shutting down")
		}(sl)
	}
	wg.Wait()
	s.hub.Close()

	s.listenMu.Lock()
	srv := s.httpServer
	ln := s.listener
	s.listenMu.Unlock()

	var errs []error
	if srv != nil {
		if err := srv.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	} else if ln != nil {
		if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Server) activeState() (*core.Engine, *harness.Runner) {
	return s.defaultSlot().activeState()
}

func (s *Server) activeRegistry() *mcp.ClientRegistry {
	return s.defaultSlot().activeRegistry()
}

func (s *Server) listPendingApprovals() []*pendingApproval {
	return s.defaultSlot().listPendingApprovals()
}

func (s *Server) abortPendingApprovals(reason string) {
	s.defaultSlot().abortPendingApprovals(s, reason)
}

func (s *Server) abortActiveChat(reason string) bool {
	return s.defaultSlot().abortActiveChat(s, reason)
}

func (s *Server) registerTerminalCleanup(fn func()) uint64 {
	return s.defaultSlot().registerTerminalCleanup(fn)
}

func (s *Server) unregisterTerminalCleanup(id uint64) {
	s.defaultSlot().unregisterTerminalCleanup(id)
}

func (s *Server) closeAllTerminals() {
	s.defaultSlot().closeAllTerminals()
}

func (s *Server) buildMux() *http.ServeMux {
	mux := http.NewServeMux()

	// Auth & SPA shell
	mux.HandleFunc("GET /auth", s.redeemBootstrapToken)
	mux.HandleFunc("GET /preview/{path...}", s.handlePreview)
	mux.HandleFunc("GET /preview", s.handlePreview)
	mux.HandleFunc("GET /api/v1/preview/{path...}", s.handlePreview)
	mux.HandleFunc("GET /api/v1/preview", s.handlePreview)
	mux.HandleFunc("GET /", s.handleSPAOrBootstrap)

	// Auth API
	mux.HandleFunc("GET /api/v1/health", s.withSlot(s.handleHealth))
	mux.HandleFunc("GET /api/v1/auth/session", s.handleAuthSession)

	// Multiplexed SSE & Pure-Go PTY WebSocket
	mux.HandleFunc("GET /api/v1/events", s.handleEvents)
	mux.HandleFunc("GET /api/v1/terminal/ws", s.handleTerminalWS)

	// Setup, Keys, Project & Multi-Workspace Pool
	mux.HandleFunc("GET /api/v1/setup/status", s.withSlot(s.handleSetupStatus))
	mux.HandleFunc("POST /api/v1/keys/probe", s.withSlot(s.handleKeysProbe))
	mux.HandleFunc("PUT /api/v1/keys", s.withSlot(s.handleKeysPut))
	mux.HandleFunc("GET /api/v1/project", s.withSlot(s.handleProjectGet))
	mux.HandleFunc("POST /api/v1/project/open", s.handleProjectOpen)
	mux.HandleFunc("GET /api/v1/project/browse", s.withSlot(s.handleProjectBrowse))
	mux.HandleFunc("GET /api/v1/workspaces", s.handleWorkspacesList)
	mux.HandleFunc("POST /api/v1/workspaces/open", s.handleWorkspacesOpen)
	mux.HandleFunc("DELETE /api/v1/workspaces/{id}", s.handleWorkspacesDelete)

	// Mounts, Files & Ignore
	mux.HandleFunc("GET /api/v1/mounts", s.withSlot(s.handleMountsList))
	mux.HandleFunc("PATCH /api/v1/mounts/mode", s.withSlot(s.handleMountsModePatch))
	mux.HandleFunc("GET /api/v1/files/content", s.withSlot(s.handleFileContent))
	mux.HandleFunc("GET /api/v1/ignore", s.withSlot(s.handleIgnoreGet))
	mux.HandleFunc("POST /api/v1/ignore", s.withSlot(s.handleIgnorePost))
	mux.HandleFunc("POST /api/v1/ignore/test", s.withSlot(s.handleIgnoreTest))
	mux.HandleFunc("POST /api/v1/ignore/convert-gitignore", s.withSlot(s.handleIgnoreConvertGitignore))

	// Chat, Threads & Side-chat
	mux.HandleFunc("GET /api/v1/threads", s.withSlot(s.handleThreadsList))
	mux.HandleFunc("POST /api/v1/threads", s.withSlot(s.handleThreadsCreateOrSelect))
	mux.HandleFunc("GET /api/v1/threads/{id}/events", s.withSlot(s.handleThreadEvents))
	mux.HandleFunc("POST /api/v1/chat/send", s.withSlot(s.handleChatSend))
	mux.HandleFunc("POST /api/v1/chat/abort", s.withSlot(s.handleChatAbort))
	mux.HandleFunc("POST /api/v1/chat/btw", s.withSlot(s.handleChatBtw))
	mux.HandleFunc("POST /api/v1/chat/btw/promote", s.withSlot(s.handleChatBtwPromote))
	mux.HandleFunc("POST /api/v1/chat/btw/pin", s.withSlot(s.handleChatBtwPin))
	mux.HandleFunc("GET /api/v1/chat/approvals", s.withSlot(s.handleChatApprovalsList))
	mux.HandleFunc("POST /api/v1/chat/approval", s.withSlot(s.handleChatApproval))
	mux.HandleFunc("POST /api/v1/chat/compact", s.withSlot(s.handleChatCompact))

	// Crews
	mux.HandleFunc("GET /api/v1/crews", s.withSlot(s.handleCrewsList))
	mux.HandleFunc("GET /api/v1/crews/{id}/messages", s.withSlot(s.handleCrewMessages))
	mux.HandleFunc("POST /api/v1/crews/{id}/abort", s.withSlot(s.handleCrewAbort))
	mux.HandleFunc("POST /api/v1/crews/{id}/release-lock", s.withSlot(s.handleCrewReleaseLock))

	// Diffs & Safe 1-Click Undo
	mux.HandleFunc("GET /api/v1/diffs", s.withSlot(s.handleDiffsGet))
	mux.HandleFunc("POST /api/v1/diffs/undo-turn", s.withSlot(s.handleDiffsUndoTurn))
	mux.HandleFunc("POST /api/v1/diffs/undo-file", s.withSlot(s.handleDiffsUndoFile))
	mux.HandleFunc("POST /api/v1/diffs/undo-crew", s.withSlot(s.handleDiffsUndoCrew))

	// Plan, Todos, Tokens & Grants
	mux.HandleFunc("GET /api/v1/plan", s.withSlot(s.handlePlanGet))
	mux.HandleFunc("PUT /api/v1/plan", s.withSlot(s.handlePlanPut))
	mux.HandleFunc("POST /api/v1/plan/start-building", s.withSlot(s.handlePlanStartBuilding))
	mux.HandleFunc("GET /api/v1/todos", s.withSlot(s.handleTodosList))
	mux.HandleFunc("GET /api/v1/tokens", s.withSlot(s.handleTokensGet))
	mux.HandleFunc("GET /api/v1/telemetry/summary", s.withSlot(s.handleTelemetrySummary))
	mux.HandleFunc("GET /api/v1/telemetry/traces", s.withSlot(s.handleTelemetryTraces))
	mux.HandleFunc("POST /api/v1/telemetry/prune", s.withSlot(s.handleTelemetryPrune))
	mux.HandleFunc("GET /api/v1/cache/status", s.withSlot(s.handleCacheStatus))
	mux.HandleFunc("POST /api/v1/cache/reindex", s.withSlot(s.handleCacheReindex))
	mux.HandleFunc("GET /api/v1/grants", s.withSlot(s.handleGrantsList))
	mux.HandleFunc("DELETE /api/v1/grants", s.withSlot(s.handleGrantsDelete))

	// Customize (/mcp, /skills, /memory), Settings & Doctor
	mux.HandleFunc("GET /api/v1/mcp", s.withSlot(s.handleMCPList))
	mux.HandleFunc("POST /api/v1/mcp", s.withSlot(s.handleMCPCreate))
	mux.HandleFunc("PATCH /api/v1/mcp/{name}", s.withSlot(s.handleMCPPatch))
	mux.HandleFunc("DELETE /api/v1/mcp/{name}", s.withSlot(s.handleMCPDelete))
	mux.HandleFunc("POST /api/v1/mcp/test", s.withSlot(s.handleMCPTest))
	mux.HandleFunc("POST /api/v1/mcp/import", s.withSlot(s.handleMCPImport))
	mux.HandleFunc("POST /api/v1/mcp/resync", s.withSlot(s.handleMCPResync))
	mux.HandleFunc("POST /api/v1/mcp/{name}/toggle", s.withSlot(s.handleMCPToggle))

	mux.HandleFunc("GET /api/v1/skills", s.withSlot(s.handleSkillsList))
	mux.HandleFunc("PUT /api/v1/skills", s.withSlot(s.handleSkillsPut))
	mux.HandleFunc("GET /api/v1/memory", s.withSlot(s.handleMemoryGet))
	mux.HandleFunc("POST /api/v1/memory", s.withSlot(s.handleMemoryPost))
	mux.HandleFunc("DELETE /api/v1/memory", s.withSlot(s.handleMemoryDelete))
	mux.HandleFunc("GET /api/v1/settings", s.withSlot(s.handleSettingsGet))
	mux.HandleFunc("PUT /api/v1/settings", s.withSlot(s.handleSettingsPut))
	mux.HandleFunc("POST /api/v1/doctor", s.withSlot(s.handleDoctorPost))

	return mux
}

func (s *Server) withSlot(h func(*WorkspaceSlot, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		slot, ok := s.slotForRequest(w, r)
		if !ok {
			return
		}
		h(slot, w, r)
	}
}

func (s *Server) handleSPAOrBootstrap(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/" && r.URL.Query().Has("token") {
		s.redeemBootstrapToken(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, http.StatusNotFound, "api route not found")
		return
	}

	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "embedded dist unavailable")
		return
	}
	cleanPath := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if cleanPath != "" {
		if info, err := fs.Stat(sub, cleanPath); err == nil && !info.IsDir() {
			if strings.HasSuffix(cleanPath, ".html") {
				w.Header().Set("Cache-Control", "no-store")
			}
			http.FileServer(http.FS(sub)).ServeHTTP(w, r)
			return
		}
	}

	indexBytes, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		writeError(w, http.StatusNotFound, "index.html not found")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(indexBytes)
}

func (s *Server) activeSnapshotStore() *snapshot.Store {
	return s.defaultSlot().snapshotStore()
}

func (s *Server) startChatTurn(prompt, threadID string) (string, error) {
	slot := s.defaultSlot()
	if slot == nil {
		return "", fmt.Errorf("workspace runner unavailable")
	}
	return slot.startChatTurn(s, prompt, threadID)
}

var errTurnAlreadyActive = errors.New("chat turn already in progress")

// IsHeadlessEnvironment reports whether the current process is running inside SSH
// or a Linux environment without a graphical display server.
func IsHeadlessEnvironment() bool {
	for _, envName := range []string{"SSH_TTY", "SSH_CONNECTION", "SSH_CLIENT", "CI"} {
		if strings.TrimSpace(os.Getenv(envName)) != "" {
			return true
		}
	}
	if _, ok := os.LookupEnv("DISPLAY"); !ok {
		if _, wOk := os.LookupEnv("WAYLAND_DISPLAY"); !wOk {
			if os.PathSeparator == '/' && !isDarwinOS() {
				return true
			}
		}
	}
	return false
}

func isDarwinOS() bool {
	return strings.EqualFold(os.Getenv("OSTYPE"), "darwin") || fileExists("/System/Library/CoreServices/SystemVersion.plist")
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func decodeJSONBody(r *http.Request, dst any) error {
	if r.Body == nil {
		return fmt.Errorf("empty request body")
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 2<<20))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}

func decodeOptionalJSONBody(r *http.Request, dst any) error {
	if r.Body == nil || r.ContentLength == 0 {
		return nil
	}
	err := decodeJSONBody(r, dst)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{
		"error": msg,
	})
}
