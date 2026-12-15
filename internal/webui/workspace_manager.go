package webui

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	tetherctx "github.com/crossparties/tether/internal/context"
	"github.com/crossparties/tether/internal/core"
	"github.com/crossparties/tether/internal/harness"
	"github.com/crossparties/tether/internal/mcp"
	"github.com/crossparties/tether/internal/mount"
	"github.com/crossparties/tether/internal/safety"
	"github.com/crossparties/tether/internal/snapshot"
)

const (
	// DefaultMaxWarmWorkspaces bounds concurrent in-memory workspaces per tether web server.
	DefaultMaxWarmWorkspaces = 4
	maxAllowedWarmWorkspaces = 16
	defaultWarmSweepInterval = 295 * time.Second
)

var errWorkspaceNotFound = errors.New("workspace not found in active pool")

type errAllWorkspacesBusy struct {
	MaxSlots  int
	BusySlots []map[string]any
}

func (e *errAllWorkspacesBusy) Error() string {
	return fmt.Sprintf("all %d warm workspace slots are busy; close an idle or finished workspace first", e.MaxSlots)
}

// workspaceIDForPath derives a deterministic, URL-safe ID for a canonical workspace path.
func workspaceIDForPath(rawPath string) string {
	canon := canonicalWorkspacePath(rawPath)
	sum := sha256.Sum256([]byte(canon))
	return "ws-" + hex.EncodeToString(sum[:6])
}

func canonicalWorkspacePath(rawPath string) string {
	clean := strings.TrimSpace(rawPath)
	if clean == "" {
		return "."
	}
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != "" {
		clean = resolved
	}
	return filepath.Clean(clean)
}

// WorkspaceSlot encapsulates all runtime state for one active workspace inside Server
// so multiple root repositories can execute turns, approvals, Crews, and terminals in parallel.
type WorkspaceSlot struct {
	ID            string
	Workspace     string
	ownsResources bool

	stateMu  sync.RWMutex
	engine   *core.Engine
	runner   *harness.Runner
	registry *mcp.ClientRegistry

	turnMu             sync.Mutex
	activeTurnCtx      context.Context
	activeTurnCancel   context.CancelFunc
	activeTurnID       string
	activeTurnPrompt   string
	activeTurnActivity harness.TurnActivity
	activeTurnDone     chan struct{}

	approvalMu       sync.Mutex
	pendingApprovals map[string]*pendingApproval

	termMu       sync.Mutex
	termCleanups map[uint64]func()
	termSeq      uint64

	mcpTestMu sync.Mutex
	testedMCP map[string]string

	mountCacheMu      sync.Mutex
	mountCacheBuiltAt time.Time
	mountCacheMounted []mountedFileView
	mountCacheHidden  []mountedFileView
	mountCacheLeases  []mount.LeaseInfo

	lastActiveMu sync.Mutex
	lastActiveAt time.Time
}

const mountCacheTTL = 3 * time.Second

type mountedFileView struct {
	RelPath        string           `json:"rel_path"`
	Ext            string           `json:"ext"`
	SizeBytes      int64            `json:"size_bytes"`
	SizeHuman      string           `json:"size_human"`
	AccessMode     mount.AccessMode `json:"access_mode"`
	Source         string           `json:"source"`
	MatchedPattern string           `json:"matched_pattern,omitempty"`
	Reason         string           `json:"reason,omitempty"`
	IsBuiltin      bool             `json:"is_builtin,omitempty"`
	LeaseCrewID    string           `json:"lease_crew_id,omitempty"`
	LeaseExpiresAt string           `json:"lease_expires_at,omitempty"`
}

func (slot *WorkspaceSlot) invalidateMountCache() {
	if slot == nil {
		return
	}
	slot.mountCacheMu.Lock()
	slot.mountCacheBuiltAt = time.Time{}
	slot.mountCacheMounted = nil
	slot.mountCacheHidden = nil
	slot.mountCacheLeases = nil
	slot.mountCacheMu.Unlock()
}

func (slot *WorkspaceSlot) cachedMountWalk(eng *core.Engine, forceRefresh bool) ([]mountedFileView, []mountedFileView, []mount.LeaseInfo) {
	if slot != nil && !forceRefresh {
		slot.mountCacheMu.Lock()
		if !slot.mountCacheBuiltAt.IsZero() && time.Since(slot.mountCacheBuiltAt) < mountCacheTTL {
			mounted := slot.mountCacheMounted
			hidden := slot.mountCacheHidden
			leases := slot.mountCacheLeases
			slot.mountCacheMu.Unlock()
			return mounted, hidden, leases
		}
		slot.mountCacheMu.Unlock()
	}

	m := eng.Mount()
	leases, _ := m.ListActiveLeases()
	leaseByPath := make(map[string]mount.LeaseInfo)
	for _, l := range leases {
		for _, f := range l.Files {
			leaseByPath[f] = l
		}
	}

	mountedItems := make([]mountedFileView, 0, 64)
	unmountedItems := make([]mountedFileView, 0, 16)

	absRoot := m.Workspace()
	_ = filepath.WalkDir(absRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if path != absRoot && (name == ".git" || name == ".tether" || name == ".ssh" || mount.IsDefaultSkipDirName(name)) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, rerr := filepath.Rel(absRoot, path)
		if rerr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if mount.IsInternalSubstrateRel(relSlash) {
			return nil
		}

		var sizeBytes int64
		if fi, serr := d.Info(); serr == nil {
			sizeBytes = fi.Size()
		}
		ext := strings.ToLower(filepath.Ext(name))
		if ext == "" {
			ext = name
		}

		dec := m.AuthorizePath(relSlash, mount.OpRead, "code")
		if dec.Allowed && !dec.IsDir {
			mode := dec.AccessMode
			if mode == "" {
				mode = mount.AccessRW
			}
			source := "default"
			if _, ok := m.GetMountedMode(relSlash); ok {
				source = "manual"
			} else if mount.IsPolicyConfigRel(relSlash) {
				mode = mount.AccessGuarded
				source = "builtin"
			}
			item := mountedFileView{
				RelPath:    relSlash,
				Ext:        ext,
				SizeBytes:  sizeBytes,
				SizeHuman:  tetherctx.FormatByteSize(sizeBytes),
				AccessMode: mode,
				Source:     source,
			}
			if l, ok := leaseByPath[relSlash]; ok {
				item.LeaseCrewID = l.CrewID
				item.LeaseExpiresAt = l.ExpiresAt.Format(time.RFC3339)
			}
			mountedItems = append(mountedItems, item)
			return nil
		}

		unmountSource := "tetherignore"
		if dec.IsBuiltin {
			unmountSource = "auto-secret"
		} else if ov, ok := m.GetMountedMode(relSlash); ok && ov == mount.AccessIgnored {
			unmountSource = "manual"
		}
		unmountedItems = append(unmountedItems, mountedFileView{
			RelPath:        relSlash,
			Ext:            ext,
			SizeBytes:      sizeBytes,
			SizeHuman:      tetherctx.FormatByteSize(sizeBytes),
			AccessMode:     mount.AccessIgnored,
			Source:         unmountSource,
			MatchedPattern: dec.MatchedPattern,
			Reason:         dec.Reason,
			IsBuiltin:      dec.IsBuiltin,
		})
		return nil
	})

	sort.Slice(mountedItems, func(i, j int) bool {
		return mountedItems[i].RelPath < mountedItems[j].RelPath
	})
	sort.Slice(unmountedItems, func(i, j int) bool {
		return unmountedItems[i].RelPath < unmountedItems[j].RelPath
	})

	if slot != nil {
		slot.mountCacheMu.Lock()
		slot.mountCacheBuiltAt = time.Now()
		slot.mountCacheMounted = mountedItems
		slot.mountCacheHidden = unmountedItems
		slot.mountCacheLeases = leases
		slot.mountCacheMu.Unlock()
	}
	return mountedItems, unmountedItems, leases
}

func newWorkspaceSlot(eng *core.Engine, run *harness.Runner, reg *mcp.ClientRegistry, owns bool) *WorkspaceSlot {
	ws := ""
	if eng != nil {
		ws = eng.Workspace
	}
	canon := canonicalWorkspacePath(ws)
	return &WorkspaceSlot{
		ID:               workspaceIDForPath(canon),
		Workspace:        canon,
		ownsResources:    owns,
		engine:           eng,
		runner:           run,
		registry:         reg,
		pendingApprovals: make(map[string]*pendingApproval),
		termCleanups:     make(map[uint64]func()),
		testedMCP:        make(map[string]string),
		lastActiveAt:     time.Now(),
	}
}

func (slot *WorkspaceSlot) touch() {
	if slot == nil {
		return
	}
	slot.lastActiveMu.Lock()
	slot.lastActiveAt = time.Now()
	slot.lastActiveMu.Unlock()
}

func (slot *WorkspaceSlot) lastActive() time.Time {
	if slot == nil {
		return time.Time{}
	}
	slot.lastActiveMu.Lock()
	defer slot.lastActiveMu.Unlock()
	return slot.lastActiveAt
}

func (slot *WorkspaceSlot) activeState() (*core.Engine, *harness.Runner) {
	if slot == nil {
		return nil, nil
	}
	slot.stateMu.RLock()
	defer slot.stateMu.RUnlock()
	return slot.engine, slot.runner
}

func (slot *WorkspaceSlot) activeRegistry() *mcp.ClientRegistry {
	if slot == nil {
		return nil
	}
	slot.stateMu.RLock()
	defer slot.stateMu.RUnlock()
	return slot.registry
}

func (slot *WorkspaceSlot) snapshotStore() *snapshot.Store {
	eng, _ := slot.activeState()
	if eng == nil {
		return nil
	}
	return snapshot.New(eng.Workspace)
}

func (slot *WorkspaceSlot) turnState() (bool, string) {
	if slot == nil {
		return false, ""
	}
	slot.turnMu.Lock()
	defer slot.turnMu.Unlock()
	return slot.activeTurnCancel != nil, slot.activeTurnID
}

func (slot *WorkspaceSlot) turnSnapshot() (bool, string, string, *harness.TurnActivity) {
	if slot == nil {
		return false, "", "", nil
	}
	slot.turnMu.Lock()
	defer slot.turnMu.Unlock()
	if slot.activeTurnCancel == nil {
		return false, "", "", nil
	}
	act := slot.activeTurnActivity
	return true, slot.activeTurnID, slot.activeTurnPrompt, &act
}

func (slot *WorkspaceSlot) updateActivity(s *Server, act harness.TurnActivity) {
	if slot == nil {
		return
	}
	now := time.Now().UnixMilli()
	if act.LastActivityAt == 0 {
		act.LastActivityAt = now
	}

	slot.turnMu.Lock()
	if slot.activeTurnCancel == nil {
		slot.turnMu.Unlock()
		return
	}
	if act.StartedAt == 0 {
		if slot.activeTurnActivity.Phase == act.Phase && slot.activeTurnActivity.Detail == act.Detail && slot.activeTurnActivity.StartedAt > 0 {
			act.StartedAt = slot.activeTurnActivity.StartedAt
		} else {
			act.StartedAt = now
		}
	}
	// Preserve turn-level dispatch metadata across sub-phase updates within the same turn.
	if act.Step == 0 && slot.activeTurnActivity.Step > 0 {
		act.Step = slot.activeTurnActivity.Step
	}
	if act.PromptPreview == "" && slot.activeTurnActivity.PromptPreview != "" {
		act.PromptPreview = slot.activeTurnActivity.PromptPreview
	}
	if act.MessageCount == 0 && slot.activeTurnActivity.MessageCount > 0 {
		act.MessageCount = slot.activeTurnActivity.MessageCount
	}
	if act.EstTokens == 0 && slot.activeTurnActivity.EstTokens > 0 {
		act.EstTokens = slot.activeTurnActivity.EstTokens
	}
	if act.Provider == "" && slot.activeTurnActivity.Provider != "" {
		act.Provider = slot.activeTurnActivity.Provider
	}
	if act.Model == "" && slot.activeTurnActivity.Model != "" {
		act.Model = slot.activeTurnActivity.Model
	}
	slot.activeTurnActivity = act
	turnID := slot.activeTurnID
	activePrompt := slot.activeTurnPrompt
	slot.turnMu.Unlock()

	if s == nil || s.hub == nil {
		return
	}
	threadID := ""
	if _, run := slot.activeState(); run != nil {
		threadID = run.ThreadID()
	}
	s.hub.PublishWorkspace(slot.ID, "turn.activity", map[string]any{
		"thread_id":        threadID,
		"turn_id":          turnID,
		"active_prompt":    activePrompt,
		"phase":            act.Phase,
		"detail":           act.Detail,
		"tool":             act.Tool,
		"provider":         act.Provider,
		"model":            act.Model,
		"step":             act.Step,
		"message_count":    act.MessageCount,
		"est_tokens":       act.EstTokens,
		"prompt_preview":   act.PromptPreview,
		"channel":          act.Channel,
		"started_at":       act.StartedAt,
		"last_activity_at": act.LastActivityAt,
	})
}

func (slot *WorkspaceSlot) isBusy() (bool, string) {
	if slot == nil {
		return false, ""
	}
	slot.turnMu.Lock()
	hasTurn := slot.activeTurnCancel != nil
	slot.turnMu.Unlock()
	if hasTurn {
		return true, "active chat turn"
	}

	slot.approvalMu.Lock()
	hasApprovals := len(slot.pendingApprovals) > 0
	slot.approvalMu.Unlock()
	if hasApprovals {
		return true, "pending approval"
	}

	slot.termMu.Lock()
	hasTerms := len(slot.termCleanups) > 0
	slot.termMu.Unlock()
	if hasTerms {
		return true, "open terminal"
	}

	eng, _ := slot.activeState()
	if eng != nil {
		if crews, err := eng.ListCrewSessions(""); err == nil {
			for _, c := range crews {
				st := strings.ToLower(strings.TrimSpace(c.Status))
				if st == "running" || st == "active" {
					return true, "active crew"
				}
			}
		}
	}
	return false, ""
}

func (slot *WorkspaceSlot) listPendingApprovals() []*pendingApproval {
	if slot == nil {
		return []*pendingApproval{}
	}
	slot.approvalMu.Lock()
	defer slot.approvalMu.Unlock()
	if len(slot.pendingApprovals) == 0 {
		return []*pendingApproval{}
	}
	out := make([]*pendingApproval, 0, len(slot.pendingApprovals))
	for _, a := range slot.pendingApprovals {
		cp := *a
		cp.replyCh = nil
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out
}

func (slot *WorkspaceSlot) abortPendingApprovals(s *Server, reason string) {
	if slot == nil {
		return
	}
	slot.approvalMu.Lock()
	pending := make([]*pendingApproval, 0, len(slot.pendingApprovals))
	for id, req := range slot.pendingApprovals {
		pending = append(pending, req)
		delete(slot.pendingApprovals, id)
	}
	slot.approvalMu.Unlock()

	for _, req := range pending {
		select {
		case req.replyCh <- approvalReply{verdict: mcp.VerdictReject, reason: reason, ok: false}:
		default:
		}
		if s != nil && s.hub != nil {
			s.hub.PublishWorkspace(slot.ID, "approval.resolved", map[string]any{
				"id":      req.ID,
				"verdict": "reject",
				"reason":  reason,
			})
		}
	}
}

func (slot *WorkspaceSlot) abortActiveChat(s *Server, reason string) bool {
	if slot == nil {
		return false
	}
	slot.abortPendingApprovals(s, reason)

	slot.turnMu.Lock()
	cancel := slot.activeTurnCancel
	turnID := slot.activeTurnID
	done := slot.activeTurnDone
	slot.turnMu.Unlock()

	if cancel == nil {
		return false
	}
	cancel()
	slot.abortPendingApprovals(s, reason)
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			// Force-release turn slot if a tool or network call ignored context cancellation.
			slot.turnMu.Lock()
			if slot.activeTurnID == turnID {
				slot.activeTurnCtx = nil
				slot.activeTurnCancel = nil
				slot.activeTurnID = ""
				slot.activeTurnPrompt = ""
				slot.activeTurnActivity = harness.TurnActivity{}
				slot.activeTurnDone = nil
			}
			slot.turnMu.Unlock()
			if s != nil && s.hub != nil {
				s.hub.PublishWorkspace(slot.ID, "chat.error", map[string]any{
					"turn_id": turnID,
					"error":   reason,
				})
			}
		}
	}
	return true
}

func (slot *WorkspaceSlot) registerTerminalCleanup(fn func()) uint64 {
	slot.termMu.Lock()
	defer slot.termMu.Unlock()
	slot.termSeq++
	id := slot.termSeq
	slot.termCleanups[id] = fn
	return id
}

func (slot *WorkspaceSlot) unregisterTerminalCleanup(id uint64) {
	slot.termMu.Lock()
	delete(slot.termCleanups, id)
	slot.termMu.Unlock()
}

func (slot *WorkspaceSlot) closeAllTerminals() {
	if slot == nil {
		return
	}
	slot.termMu.Lock()
	fns := make([]func(), 0, len(slot.termCleanups))
	for id, fn := range slot.termCleanups {
		fns = append(fns, fn)
		delete(slot.termCleanups, id)
	}
	slot.termMu.Unlock()
	for _, fn := range fns {
		if fn != nil {
			fn()
		}
	}
}

func (slot *WorkspaceSlot) isMCPTested(name, fingerprint string) bool {
	if slot == nil {
		return false
	}
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" || fingerprint == "" {
		return false
	}
	slot.mcpTestMu.Lock()
	defer slot.mcpTestMu.Unlock()
	return slot.testedMCP[key] == fingerprint
}

func (slot *WorkspaceSlot) setMCPTested(name, fingerprint string) {
	if slot == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" || fingerprint == "" {
		return
	}
	slot.mcpTestMu.Lock()
	slot.testedMCP[key] = fingerprint
	slot.mcpTestMu.Unlock()
}

func (slot *WorkspaceSlot) clearMCPTested(name string) {
	if slot == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		return
	}
	slot.mcpTestMu.Lock()
	delete(slot.testedMCP, key)
	slot.mcpTestMu.Unlock()
}

func (slot *WorkspaceSlot) clearAllMCPTested() {
	if slot == nil {
		return
	}
	slot.mcpTestMu.Lock()
	clear(slot.testedMCP)
	slot.mcpTestMu.Unlock()
}

func (slot *WorkspaceSlot) bindRunner(s *Server) {
	if slot == nil || s == nil {
		return
	}
	_, run := slot.activeState()
	if run == nil {
		return
	}
	if s.keyGate != nil {
		run.SetKeyGate(s.keyGate)
	}
	run.SetAutoApprovePolicy(run.DefaultAutoApprovePolicy())
	run.SetAskPolicyWithReason(func(d mcp.Decision) (mcp.Verdict, string, bool) {
		return slot.webAskPolicy(s, d)
	})
	run.SetOnEvent(func(kind, detail string) {
		switch kind {
		case "turn.activity":
			var act harness.TurnActivity
			if json.Unmarshal([]byte(detail), &act) == nil {
				slot.updateActivity(s, act)
			}
		case "stuck_detection":
			// Main resumable pauses emit a structured chat.paused event with full diagnostics;
			// avoid emitting a duplicate generic notice banner for the same pause.
			if strings.HasPrefix(detail, "stuck_detection: paused") {
				return
			}
			s.hub.PublishWorkspace(slot.ID, kind, detail)
		case "keys.switched", "stream.retry_reset", "condenser.ran", "crew.status", "crew.delta", "crew.activity", "lease.updated":
			s.hub.PublishWorkspace(slot.ID, kind, detail)
		}
	})
}

func (slot *WorkspaceSlot) webAskPolicy(s *Server, d mcp.Decision) (mcp.Verdict, string, bool) {
	target := d.Path
	if target == "" {
		target = d.Command
	}
	if target == "" {
		target = d.Label
	}

	risk, riskReason := safety.ClassifyRisk(d.Tool, target)
	if d.Content != "" && (d.Tool == "write_file" || d.Tool == "edit_file") {
		ws := "."
		if eng, _ := slot.activeState(); eng != nil && eng.Workspace != "" {
			ws = eng.Workspace
		}
		if ok, specificReason := safety.IsRoutineWorkspaceEdit(d.Tool, target, d.Content, ws); !ok && strings.TrimSpace(specificReason) != "" {
			riskReason = specificReason
		}
	}

	var scopeHint string
	if d.Command != "" {
		if prefix := mcp.CommandPrefix(d.Command); prefix != "" {
			scopeHint = fmt.Sprintf("commands starting with %q", prefix)
		}
	} else if d.Path != "" {
		dir := filepath.ToSlash(filepath.Dir(d.Path))
		if dir == "." || dir == "/" || dir == "" {
			dir = filepath.ToSlash(d.Path)
		}
		scopeHint = fmt.Sprintf("changes under %q", dir)
	}

	actorID := strings.TrimSpace(d.ActorID)
	if actorID == "" {
		actorID = "main"
	}
	actorName := strings.TrimSpace(d.ActorName)
	if actorName == "" {
		if actorID == "main" {
			actorName = "Main Agent"
		} else {
			actorName = actorID
		}
	}

	slot.turnMu.Lock()
	turnCtx := slot.activeTurnCtx
	var turnDone <-chan struct{}
	if slot.activeTurnDone != nil {
		turnDone = slot.activeTurnDone
	}
	slot.turnMu.Unlock()

	if turnCtx != nil && turnCtx.Err() != nil {
		return mcp.VerdictReject, "turn aborted", false
	}
	var turnCtxDone <-chan struct{}
	if turnCtx != nil {
		turnCtxDone = turnCtx.Done()
	}

	id := fmt.Sprintf("apr-%d", s.approvalSeq.Add(1))
	req := &pendingApproval{
		ID:          id,
		WorkspaceID: slot.ID,
		Tool:        d.Tool,
		Path:        d.Path,
		Command:     d.Command,
		Label:       d.Label,
		Preview:     d.Preview,
		FullPreview: d.FullPreview,
		ScopeHint:   scopeHint,
		Risk:        string(risk),
		Reason:      riskReason,
		ForceAsk:    d.ForceAsk,
		ActorID:     actorID,
		ActorName:   actorName,
		BatchID:     d.BatchID,
		BatchIndex:  d.BatchIndex,
		BatchTotal:  d.BatchTotal,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
		replyCh:     make(chan approvalReply, 1),
	}

	slot.approvalMu.Lock()
	slot.pendingApprovals[id] = req
	slot.approvalMu.Unlock()

	defer func() {
		slot.approvalMu.Lock()
		delete(slot.pendingApprovals, id)
		slot.approvalMu.Unlock()
	}()

	s.hub.PublishWorkspace(slot.ID, "approval.required", req)
	nowMs := time.Now().UnixMilli()
	slot.updateActivity(s, harness.TurnActivity{
		Phase:          "awaiting_approval",
		Detail:         fmt.Sprintf("Awaiting approval: %s %s", d.Tool, harness.SanitizeBriefText(target, 64)),
		Tool:           d.Tool,
		StartedAt:      nowMs,
		LastActivityAt: nowMs,
	})

	timer := time.NewTimer(15 * time.Minute)
	defer timer.Stop()

	select {
	case rep := <-req.replyCh:
		resMs := time.Now().UnixMilli()
		slot.updateActivity(s, harness.TurnActivity{
			Phase:          "executing_tool",
			Detail:         fmt.Sprintf("Continuing %s…", d.Tool),
			Tool:           d.Tool,
			StartedAt:      resMs,
			LastActivityAt: resMs,
		})
		return rep.verdict, rep.reason, rep.ok
	case <-turnCtxDone:
		return mcp.VerdictReject, "turn aborted", false
	case <-turnDone:
		return mcp.VerdictReject, "turn aborted", false
	case <-s.shutdownCh:
		return mcp.VerdictReject, "server shutting down", false
	case <-timer.C:
		return mcp.VerdictReject, "approval timed out", false
	}
}

func (slot *WorkspaceSlot) startChatTurn(s *Server, prompt, threadID string) (string, error) {
	select {
	case <-s.shutdownCh:
		return "", fmt.Errorf("server is shutting down")
	default:
	}

	slot.touch()
	slot.turnMu.Lock()
	if slot.activeTurnCancel != nil {
		slot.turnMu.Unlock()
		return "", errTurnAlreadyActive
	}

	eng, run := slot.activeState()
	if eng == nil || run == nil {
		slot.turnMu.Unlock()
		return "", fmt.Errorf("workspace runner unavailable")
	}
	targetThread := strings.TrimSpace(threadID)
	if targetThread == "" {
		targetThread = run.ThreadID()
	}
	if targetThread != "" && (targetThread != run.ThreadID() || !run.HasHistory()) {
		if err := run.LoadThread(targetThread); err != nil {
			slot.turnMu.Unlock()
			return "", err
		}
	}

	turnCtx, cancel := context.WithCancel(context.Background())
	turnDone := make(chan struct{})
	turnID := fmt.Sprintf("web-%d", time.Now().UTC().UnixNano())
	nowMs := time.Now().UnixMilli()
	promptSummary := harness.SanitizeBriefText(prompt, 160)
	initialAct := harness.TurnActivity{
		Phase:          "calling_llm",
		Detail:         fmt.Sprintf("Waiting for %s…", run.ModelName()),
		StartedAt:      nowMs,
		LastActivityAt: nowMs,
	}
	slot.activeTurnCtx = turnCtx
	slot.activeTurnCancel = cancel
	slot.activeTurnID = turnID
	slot.activeTurnPrompt = promptSummary
	slot.activeTurnActivity = initialAct
	slot.activeTurnDone = turnDone
	activeThread := run.ThreadID()
	slot.turnMu.Unlock()

	slot.updateActivity(s, initialAct)
	if s.hub != nil {
		s.hub.Publish("workspaces.updated", map[string]any{"changed": "turn"})
	}

	go func() {
		var releaseOnce sync.Once
		releaseTurn := func() {
			releaseOnce.Do(func() {
				cancel()
				slot.turnMu.Lock()
				if slot.activeTurnID == turnID {
					slot.activeTurnCtx = nil
					slot.activeTurnCancel = nil
					slot.activeTurnID = ""
					slot.activeTurnPrompt = ""
					slot.activeTurnActivity = harness.TurnActivity{}
					slot.activeTurnDone = nil
				}
				slot.turnMu.Unlock()
				close(turnDone)
				if s.hub != nil {
					s.hub.Publish("workspaces.updated", map[string]any{"changed": "turn"})
				}
			})
		}
		defer releaseTurn()

		onDelta := func(kind, text string) {
			switch kind {
			case "content", "reasoning", "endstep":
				s.hub.PublishWorkspace(slot.ID, "chat.delta", map[string]any{
					"thread_id": activeThread,
					"turn_id":   turnID,
					"kind":      kind,
					"text":      text,
				})
			}
		}

		reply, err := run.RunWithOutputStream(turnCtx, prompt, io.Discard, onDelta)
		slot.touch()
		// Release active turn state before publishing chat.done / chat.paused / chat.error so
		// immediate follow-up prompts dispatched by the client never race with a stale activeTurnCancel.
		releaseTurn()
		var se *harness.StuckError
		if errors.As(err, &se) && se.Resumable {
			s.hub.PublishWorkspace(slot.ID, "chat.paused", map[string]any{
				"thread_id":  activeThread,
				"turn_id":    turnID,
				"reason":     "stuck_detection",
				"kind":       se.Kind,
				"tool":       se.Tool,
				"args_brief": se.ArgsBrief,
				"repeat":     se.Repeat,
				"message":    se.Error(),
				"hint":       se.Hint,
				"resumable":  true,
			})
		} else if err != nil {
			s.hub.PublishWorkspace(slot.ID, "chat.error", map[string]any{
				"thread_id": activeThread,
				"turn_id":   turnID,
				"error":     err.Error(),
			})
		} else {
			donePayload := map[string]any{
				"thread_id": activeThread,
				"turn_id":   turnID,
				"reply":     reply,
			}
			if run != nil {
				donePayload["provider"] = run.ProviderName()
				donePayload["model"] = run.ModelName()
			}
			s.hub.PublishWorkspace(slot.ID, "chat.done", donePayload)
		}
		slot.invalidateMountCache()
		s.hub.PublishWorkspace(slot.ID, "diff.updated", map[string]any{"thread_id": activeThread})
		s.hub.PublishWorkspace(slot.ID, "todo.updated", map[string]any{"thread_id": activeThread})
	}()

	return turnID, nil
}

func (slot *WorkspaceSlot) close(s *Server, reason string) {
	if slot == nil {
		return
	}
	slot.abortActiveChat(s, reason)
	slot.closeAllTerminals()
	slot.clearAllMCPTested()

	slot.stateMu.Lock()
	owns := slot.ownsResources
	run := slot.runner
	eng := slot.engine
	if owns {
		slot.runner = nil
		slot.engine = nil
	}
	slot.stateMu.Unlock()

	if owns {
		if run != nil {
			_ = run.Close()
		}
		if eng != nil {
			_ = eng.Close()
		}
	}
}

func (slot *WorkspaceSlot) summary(isDefault bool) map[string]any {
	eng, run := slot.activeState()
	turnActive, activeTurnID, activePrompt, turnAct := slot.turnSnapshot()
	busy, busyReason := slot.isBusy()
	pending := slot.listPendingApprovals()

	slot.termMu.Lock()
	termCount := len(slot.termCleanups)
	slot.termMu.Unlock()

	out := map[string]any{
		"id":                      slot.ID,
		"workspace":               slot.Workspace,
		"is_default":              isDefault,
		"turn_active":             turnActive,
		"active_turn_id":          activeTurnID,
		"active_prompt":           activePrompt,
		"turn_activity":           turnAct,
		"pending_approvals_count": len(pending),
		"terminals_count":         termCount,
		"busy":                    busy,
		"busy_reason":             busyReason,
		"last_active_at":          slot.lastActive().UTC().Format(time.RFC3339),
	}
	if eng != nil {
		out["branch"] = eng.Branch
		out["mode"] = eng.GetMode()
		out["session_id"] = eng.SessionID
	}
	if run != nil {
		out["provider"] = run.ProviderName()
		out["model"] = run.ModelName()
		out["thread_id"] = run.ThreadID()
	}
	return out
}

// --- Server WorkspaceManager helpers ---

func (s *Server) requestedWorkspaceID(r *http.Request) string {
	if r == nil {
		return ""
	}
	if h := strings.TrimSpace(r.Header.Get("X-Tether-Workspace")); h != "" {
		return h
	}
	return strings.TrimSpace(r.URL.Query().Get("workspace"))
}

func (s *Server) defaultSlot() *WorkspaceSlot {
	s.slotsMu.RLock()
	defer s.slotsMu.RUnlock()
	if slot, ok := s.slots[s.defaultSlotID]; ok && slot != nil {
		return slot
	}
	for _, slot := range s.slots {
		if slot != nil {
			return slot
		}
	}
	return nil
}

func (s *Server) resolveSlot(r *http.Request) (*WorkspaceSlot, error) {
	reqID := s.requestedWorkspaceID(r)
	if reqID == "" {
		slot := s.defaultSlot()
		if slot == nil {
			return nil, errWorkspaceNotFound
		}
		slot.touch()
		return slot, nil
	}

	s.slotsMu.RLock()
	slot := s.slots[reqID]
	s.slotsMu.RUnlock()
	if slot == nil {
		return nil, errWorkspaceNotFound
	}
	slot.touch()
	return slot, nil
}

func (s *Server) slotForRequest(w http.ResponseWriter, r *http.Request) (*WorkspaceSlot, bool) {
	slot, err := s.resolveSlot(r)
	if err != nil {
		if s.requestedWorkspaceID(r) != "" {
			writeError(w, http.StatusNotFound, "workspace slot not found")
			return nil, false
		}
		writeError(w, http.StatusServiceUnavailable, "workspace engine unavailable")
		return nil, false
	}
	return slot, true
}

func (s *Server) reloadSiblingKeyPools(exceptSlotID string) {
	s.slotsMu.RLock()
	siblings := make([]*WorkspaceSlot, 0, len(s.slots))
	for id, sl := range s.slots {
		if id != exceptSlotID && sl != nil {
			siblings = append(siblings, sl)
		}
	}
	s.slotsMu.RUnlock()

	for _, sl := range siblings {
		if _, run := sl.activeState(); run != nil {
			_ = run.ReloadKeyPool()
			if s.keyGate != nil {
				run.SetKeyGate(s.keyGate)
			}
		}
	}
}

func (s *Server) listWorkspaceSummaries() ([]map[string]any, string) {
	s.slotsMu.RLock()
	defID := s.defaultSlotID
	list := make([]*WorkspaceSlot, 0, len(s.slots))
	for _, slot := range s.slots {
		list = append(list, slot)
	}
	s.slotsMu.RUnlock()

	sort.Slice(list, func(i, j int) bool {
		if list[i].ID == defID {
			return true
		}
		if list[j].ID == defID {
			return false
		}
		return list[i].lastActive().After(list[j].lastActive())
	})

	out := make([]map[string]any, 0, len(list))
	for _, slot := range list {
		out = append(out, slot.summary(slot.ID == defID))
	}
	return out, defID
}

// openWorkspaceSlot opens or focuses wsPath inside the multi-workspace pool without
// disrupting sibling workspaces. If the pool is at capacity, the oldest idle LRU slot
// is evicted cleanly; if all slots are busy, errAllWorkspacesBusy is returned.
func (s *Server) openWorkspaceSlot(rawPath string, initWorkspace bool, setDefault bool) (*WorkspaceSlot, error) {
	expanded := expandUserHome(strings.TrimSpace(rawPath))
	if expanded == "" {
		return nil, fmt.Errorf("path is required")
	}
	absPath, err := filepath.Abs(expanded)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(absPath)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("directory %q does not exist", absPath)
	}

	ws, err := core.DetectWorkspace(absPath)
	if err != nil || ws == "" {
		ws = absPath
	}
	ws = canonicalWorkspacePath(ws)
	wsID := workspaceIDForPath(ws)

	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()

	select {
	case <-s.shutdownCh:
		return nil, fmt.Errorf("server is shutting down")
	default:
	}

	// Fast path: workspace already warm in pool -> reuse without disrupting running turns/terminals!
	s.slotsMu.Lock()
	existing := s.slots[wsID]
	if existing != nil {
		if setDefault {
			s.defaultSlotID = wsID
		}
		s.slotsMu.Unlock()
		existing.touch()
		if initWorkspace {
			if eng, _ := existing.activeState(); eng != nil {
				_ = eng.EnsureGitignore()
				_, _, _ = mount.InitIgnoreFile(ws, eng.WriteDB())
				for k, v := range core.DetectProjectSettings(ws) {
					_ = eng.SetProjectSetting(k, v)
				}
			}
		}
		s.hub.Publish("workspaces.updated", map[string]any{"default_workspace_id": s.defaultSlotID})
		return existing, nil
	}

	// Capacity check: pick oldest idle LRU slot to evict if pool is full.
	var victim *WorkspaceSlot
	if len(s.slots) >= s.maxWarmSlots {
		var busySummaries []map[string]any
		for _, cand := range s.slots {
			if busy, _ := cand.isBusy(); busy {
				busySummaries = append(busySummaries, cand.summary(cand.ID == s.defaultSlotID))
				continue
			}
			if victim == nil || cand.lastActive().Before(victim.lastActive()) {
				victim = cand
			}
		}
		if victim == nil {
			s.slotsMu.Unlock()
			return nil, &errAllWorkspacesBusy{MaxSlots: s.maxWarmSlots, BusySlots: busySummaries}
		}
	}
	s.slotsMu.Unlock()

	newEng, err := core.NewEngine(ws)
	if err != nil {
		return nil, fmt.Errorf("open workspace: %w", err)
	}
	if initWorkspace {
		_ = newEng.EnsureGitignore()
		_, _, _ = mount.InitIgnoreFile(ws, newEng.WriteDB())
		for k, v := range core.DetectProjectSettings(ws) {
			_ = newEng.SetProjectSetting(k, v)
		}
	}

	newCfg := s.baseRunnerCfg
	newCfg.SharedKeyGate = s.keyGate
	newRun := harness.NewRunner(newEng, newCfg)
	_ = newRun.LoadThread(newEng.SessionID)
	newReg := mcp.NewClientRegistry(ws)

	slot := newWorkspaceSlot(newEng, newRun, newReg, true)
	slot.bindRunner(s)

	s.slotsMu.Lock()
	// Re-verify capacity and victim idle status under slotsMu to close the TOCTOU window
	// where the pre-selected victim started an active turn/approval/PTY during NewEngine.
	if len(s.slots) >= s.maxWarmSlots {
		victim = nil
		var busySummaries []map[string]any
		for _, cand := range s.slots {
			if busy, _ := cand.isBusy(); busy {
				busySummaries = append(busySummaries, cand.summary(cand.ID == s.defaultSlotID))
				continue
			}
			if victim == nil || cand.lastActive().Before(victim.lastActive()) {
				victim = cand
			}
		}
		if victim == nil {
			s.slotsMu.Unlock()
			_ = newRun.Close()
			_ = newEng.Close()
			return nil, &errAllWorkspacesBusy{MaxSlots: s.maxWarmSlots, BusySlots: busySummaries}
		}
		delete(s.slots, victim.ID)
	}
	s.slots[slot.ID] = slot
	if setDefault || s.defaultSlotID == "" || (victim != nil && s.defaultSlotID == victim.ID) {
		s.defaultSlotID = slot.ID
	}
	defID := s.defaultSlotID
	s.slotsMu.Unlock()

	// Evict outside slotsMu to maintain strict lock ordering.
	if victim != nil {
		victim.close(s, "workspace evicted (LRU)")
	}

	s.hub.PublishWorkspace(slot.ID, "mount.updated", map[string]any{"workspace": ws})
	s.hub.PublishWorkspace(slot.ID, "plan.updated", map[string]any{"workspace": ws, "mode": newEng.GetMode()})
	s.hub.PublishWorkspace(slot.ID, "diff.updated", map[string]any{"workspace": ws})
	s.hub.Publish("workspaces.updated", map[string]any{"default_workspace_id": defID, "opened_workspace_id": slot.ID})
	return slot, nil
}

func (s *Server) closeWorkspaceSlot(wsID string, force bool) error {
	id := strings.TrimSpace(wsID)
	if id == "" {
		return errWorkspaceNotFound
	}

	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()

	s.slotsMu.Lock()
	slot := s.slots[id]
	if slot == nil {
		s.slotsMu.Unlock()
		return errWorkspaceNotFound
	}
	if len(s.slots) <= 1 {
		s.slotsMu.Unlock()
		return fmt.Errorf("cannot close the only active workspace")
	}
	if !force {
		if busy, reason := slot.isBusy(); busy {
			s.slotsMu.Unlock()
			return fmt.Errorf("workspace is busy (%s); pass force=true to abort and close", reason)
		}
	}
	delete(s.slots, id)
	if s.defaultSlotID == id {
		for nextID := range s.slots {
			s.defaultSlotID = nextID
			break
		}
	}
	defID := s.defaultSlotID
	s.slotsMu.Unlock()

	slot.close(s, "workspace closed by user")
	s.hub.Publish("workspaces.updated", map[string]any{"default_workspace_id": defID, "closed_workspace_id": id})
	return nil
}

func (s *Server) startWarmCacheScheduler(interval time.Duration) func() {
	if interval <= 0 {
		interval = defaultWarmSweepInterval
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.shutdownCh:
				return
			case <-ticker.C:
				if !s.warmCacheEnabled.Load() {
					continue
				}
				if s.keyGate != nil && s.keyGate.RecentGlobalRateLimit(5*time.Minute) {
					continue
				}
				s.slotsMu.RLock()
				slots := make([]*WorkspaceSlot, 0, len(s.slots))
				for _, sl := range s.slots {
					slots = append(slots, sl)
				}
				s.slotsMu.RUnlock()
				for _, sl := range slots {
					if busy, _ := sl.isBusy(); busy {
						continue
					}
					idle := time.Since(sl.lastActive())
					if idle < 2*time.Minute || idle > 10*time.Minute {
						continue
					}
					_, run := sl.activeState()
					if run != nil && run.HasHistory() {
						_, _ = run.WarmCache(ctx)
					}
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// --- HTTP Handlers for /api/v1/workspaces ---

func (s *Server) handleWorkspacesList(w http.ResponseWriter, _ *http.Request) {
	items, defID := s.listWorkspaceSummaries()
	writeJSON(w, http.StatusOK, map[string]any{
		"workspaces":           items,
		"default_workspace_id": defID,
		"max_warm_workspaces":  s.maxWarmSlots,
		"max_in_flight_key":    s.keyGate.MaxInFlight(),
		"warm_cache_enabled":   s.warmCacheEnabled.Load(),
	})
}

func (s *Server) handleWorkspacesOpen(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path       string `json:"path"`
		Init       bool   `json:"init"`
		SetDefault *bool  `json:"set_default"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	setDef := false
	if req.SetDefault != nil {
		setDef = *req.SetDefault
	}
	slot, err := s.openWorkspaceSlot(req.Path, req.Init, setDef)
	if err != nil {
		var busyErr *errAllWorkspacesBusy
		if errors.As(err, &busyErr) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":      busyErr.Error(),
				"busy_slots": busyErr.BusySlots,
				"max_slots":  busyErr.MaxSlots,
			})
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	items, defID := s.listWorkspaceSummaries()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                   true,
		"workspace_id":         slot.ID,
		"workspace":            slot.summary(slot.ID == defID),
		"workspaces":           items,
		"default_workspace_id": defID,
	})
}

func (s *Server) handleWorkspacesDelete(w http.ResponseWriter, r *http.Request) {
	wsID := strings.TrimSpace(r.PathValue("id"))
	force := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("force")), "true")
	if err := s.closeWorkspaceSlot(wsID, force); err != nil {
		if errors.Is(err, errWorkspaceNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		if strings.Contains(err.Error(), "busy") {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	items, defID := s.listWorkspaceSummaries()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                   true,
		"closed_workspace_id":  wsID,
		"workspaces":           items,
		"default_workspace_id": defID,
	})
}
