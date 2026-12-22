package webui

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tetherctx "github.com/crossparties/tether/internal/context"
	"github.com/crossparties/tether/internal/core"
	"github.com/crossparties/tether/internal/mcp"
	"github.com/crossparties/tether/internal/mount"
	"github.com/crossparties/tether/internal/pagination"
	"github.com/crossparties/tether/internal/preview"
	"github.com/crossparties/tether/internal/snapshot"
)

// --- Chat, Threads, Approvals & Condenser ---

func (s *Server) handleThreadsList(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, run := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	activeID := eng.SessionID
	if run != nil && run.ThreadID() != "" {
		activeID = run.ThreadID()
		_, _ = eng.EnsureThread(activeID, "Main Thread")
	}
	req := pagination.ParseOffset(r.URL.Query(), 30, 200)
	page, err := eng.ListThreadsPage(req)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	resp := map[string]any{
		"active_thread_id": activeID,
		"threads":          page.Items,
		"page":             page.Meta,
	}
	if activeID != "" {
		var activeThread *core.ConversationThread
		for i := range page.Items {
			if page.Items[i].ID == activeID {
				cp := page.Items[i]
				activeThread = &cp
				break
			}
		}
		if activeThread == nil {
			if th, gerr := eng.GetThread(activeID); gerr == nil {
				activeThread = &th
			}
		}
		if activeThread != nil {
			resp["active_thread"] = activeThread
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleThreadsCreateOrSelect(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		Mode  string `json:"mode"`
	}
	if err := decodeOptionalJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	slot.turnMu.Lock()
	defer slot.turnMu.Unlock()
	if slot.activeTurnCancel != nil {
		writeError(w, http.StatusConflict, errTurnAlreadyActive.Error())
		return
	}

	eng, run := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}

	if strings.TrimSpace(req.ID) != "" {
		if run != nil {
			if err := run.LoadThread(req.ID); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					writeError(w, http.StatusNotFound, "thread not found")
					return
				}
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		th, err := eng.GetThread(req.ID)
		if err != nil {
			writeError(w, http.StatusNotFound, "thread not found")
			return
		}
		writeJSON(w, http.StatusOK, th)
		return
	}

	th, err := eng.CreateThread("", req.Title, req.Mode)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if run != nil {
		run.ClearHistory()
		run.SetThreadID(th.ID)
	}
	writeJSON(w, http.StatusCreated, th)
}

func (s *Server) handleThreadEvents(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "thread id required")
		return
	}
	th, err := eng.GetThread(id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "thread not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if turnID := strings.TrimSpace(r.URL.Query().Get("turn_id")); turnID != "" {
		events, err := eng.ListTurnEvents(id, "", turnID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		for i := range events {
			if events[i].Role == "condensation" {
				events[i].PayloadJSON = stripCondensationMessages(events[i].PayloadJSON)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"thread":  th,
			"turn_id": turnID,
			"events":  events,
		})
		return
	}
	visibility := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("visibility")))
	req := pagination.ParseCursor(r.URL.Query(), 80, 500)
	page, err := eng.ListThreadEventsPageWithFilter(id, "", visibility, req)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	for i := range page.Items {
		if page.Items[i].Role == "condensation" {
			page.Items[i].PayloadJSON = stripCondensationMessages(page.Items[i].PayloadJSON)
		}
	}
	hiddenCount, _ := eng.CountHiddenProcessEvents(id, "")
	writeJSON(w, http.StatusOK, map[string]any{
		"thread":               th,
		"events":               page.Items,
		"page":                 page.Meta,
		"hidden_process_count": hiddenCount,
	})
}

func stripCondensationMessages(raw string) string {
	var p map[string]any
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return raw
	}
	if _, has := p["messages"]; !has {
		return raw
	}
	delete(p, "messages")
	b, err := json.Marshal(p)
	if err != nil {
		return raw
	}
	return string(b)
}

func (s *Server) handleChatSend(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	var req struct {
		Prompt   string `json:"prompt"`
		ThreadID string `json:"thread_id"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		writeError(w, http.StatusBadRequest, "prompt is required")
		return
	}

	turnID, err := slot.startChatTurn(s, prompt, req.ThreadID)
	if err != nil {
		if errors.Is(err, errTurnAlreadyActive) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	_, run := slot.activeState()
	threadID := ""
	if run != nil {
		threadID = run.ThreadID()
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"accepted":     true,
		"workspace_id": slot.ID,
		"turn_id":      turnID,
		"thread_id":    threadID,
	})
}

func (s *Server) handleChatAbort(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	aborted := slot.abortActiveChat(s, "aborted by user")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"workspace_id": slot.ID,
		"aborted":      aborted,
	})
}

func (s *Server) handleChatBtw(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	_, run := slot.activeState()
	if run == nil {
		writeError(w, http.StatusServiceUnavailable, "runner unavailable")
		return
	}
	var req struct {
		Question string `json:"question"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ans, err := run.RunSideChat(r.Context(), req.Question)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"question": strings.TrimSpace(req.Question),
		"answer":   ans,
		"usage":    run.UsageMetrics("btw"),
	})
}

func (s *Server) handleChatBtwPromote(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	active, _ := slot.turnState()
	if active {
		writeError(w, http.StatusConflict, errTurnAlreadyActive.Error())
		return
	}
	_, run := slot.activeState()
	if run == nil {
		writeError(w, http.StatusServiceUnavailable, "runner unavailable")
		return
	}
	var req struct {
		Question string `json:"question"`
		Answer   string `json:"answer"`
	}
	if err := decodeOptionalJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := run.PromoteBtwToMain(req.Question, req.Answer); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleChatBtwPin(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	_, run := slot.activeState()
	if run == nil {
		writeError(w, http.StatusServiceUnavailable, "runner unavailable")
		return
	}
	var req struct {
		Topic    string `json:"topic"`
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := decodeOptionalJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := run.PinBtwAsDecision(req.Topic, req.Decision, req.Reason); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleChatApprovalsList(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	turnActive, turnID, activePrompt, turnAct := slot.turnSnapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"workspace_id":      slot.ID,
		"turn_active":       turnActive,
		"active_turn_id":    turnID,
		"active_prompt":     activePrompt,
		"turn_activity":     turnAct,
		"pending_approvals": slot.listPendingApprovals(),
	})
}

func (s *Server) handleChatApproval(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID      string   `json:"id"`
		IDs     []string `json:"ids"`
		All     bool     `json:"all"`
		ActorID string   `json:"actor_id"`
		Verdict string   `json:"verdict"`
		Reason  string   `json:"reason"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	verdictStr := strings.ToLower(strings.TrimSpace(req.Verdict))
	var v mcp.Verdict
	switch verdictStr {
	case "once", "approve", "allow":
		v = mcp.VerdictOnce
	case "folder", "prefix":
		v = mcp.VerdictFolder
	case "session", "all":
		v = mcp.VerdictSession
	case "reject", "deny":
		v = mcp.VerdictReject
	default:
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid verdict %q (expected once, folder, session, reject)", req.Verdict))
		return
	}

	slot.approvalMu.Lock()
	var targets []*pendingApproval
	id := strings.TrimSpace(req.ID)
	actorFilter := strings.TrimSpace(req.ActorID)

	if req.All || (actorFilter != "" && id == "" && len(req.IDs) == 0) {
		for _, item := range slot.pendingApprovals {
			if actorFilter != "" && !strings.EqualFold(item.ActorID, actorFilter) {
				continue
			}
			targets = append(targets, item)
		}
		sort.Slice(targets, func(i, j int) bool {
			return targets[i].ID < targets[j].ID
		})
	} else if len(req.IDs) > 0 {
		for _, rawID := range req.IDs {
			cleanID := strings.TrimSpace(rawID)
			if cleanID == "" {
				continue
			}
			if item, ok := slot.pendingApprovals[cleanID]; ok {
				targets = append(targets, item)
			}
		}
	} else if id != "" {
		if item, ok := slot.pendingApprovals[id]; ok {
			targets = append(targets, item)
		}
	} else if len(slot.pendingApprovals) == 1 {
		for _, item := range slot.pendingApprovals {
			targets = append(targets, item)
		}
	}

	for _, t := range targets {
		delete(slot.pendingApprovals, t.ID)
	}
	slot.approvalMu.Unlock()

	if len(targets) == 0 {
		writeError(w, http.StatusNotFound, "pending approval request not found")
		return
	}

	resolvedIDs := make([]string, 0, len(targets))
	cleanReason := strings.TrimSpace(req.Reason)
	for _, target := range targets {
		resolvedIDs = append(resolvedIDs, target.ID)
		select {
		case target.replyCh <- approvalReply{verdict: v, reason: cleanReason, ok: true}:
		default:
		}
		s.hub.PublishWorkspace(slot.ID, "approval.resolved", map[string]any{
			"id":      target.ID,
			"verdict": verdictStr,
			"reason":  cleanReason,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"workspace_id": slot.ID,
		"id":           resolvedIDs[0],
		"ids":          resolvedIDs,
		"count":        len(resolvedIDs),
		"verdict":      verdictStr,
	})
}

func (s *Server) handleChatCompact(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	active, _ := slot.turnState()
	if active {
		writeError(w, http.StatusConflict, errTurnAlreadyActive.Error())
		return
	}
	_, run := slot.activeState()
	if run == nil {
		writeError(w, http.StatusServiceUnavailable, "runner unavailable")
		return
	}
	force := true
	var req struct {
		Force *bool `json:"force"`
	}
	if err := decodeOptionalJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Force != nil {
		force = *req.Force
	}

	res, err := run.CondenseHistory(r.Context(), force)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// --- Crews ---

func (s *Server) handleCrewsList(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, run := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	threadID := ""
	if r.URL.Query().Get("all") != "1" && run != nil {
		threadID = run.ThreadID()
	}
	req := pagination.ParseOffset(r.URL.Query(), 20, 200)
	page, err := eng.ListCrewSessionsPage(threadID, req)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	leases, _ := eng.Mount().ListActiveLeases()
	writeJSON(w, http.StatusOK, map[string]any{
		"crews":  page.Items,
		"page":   page.Meta,
		"leases": leases,
	})
}

func (s *Server) handleCrewMessages(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	cs, err := eng.GetCrewSession(id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "crew session not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	req := pagination.ParseCursor(r.URL.Query(), 80, 500)
	page, err := eng.ListThreadEventsPage(cs.ParentThreadID, id, req)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"crew":     cs,
		"messages": page.Items,
		"page":     page.Meta,
	})
}

func (s *Server) handleCrewAbort(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, run := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if _, err := eng.GetCrewSession(id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "crew session not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if run != nil {
		if err := run.AbortCrew(id, "aborted via Web UI"); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	} else {
		_ = eng.Mount().ReleaseLeaseLock(id)
		_ = eng.CloseCrewSession(id, "aborted", "aborted via Web UI")
		s.hub.PublishWorkspace(slot.ID, "lease.updated", map[string]any{"crew_id": id, "action": "released"})
		s.hub.PublishWorkspace(slot.ID, "crew.status", map[string]any{"crew_id": id, "status": "aborted"})
	}
	slot.invalidateMountCache()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"crew_id": id,
	})
}

func (s *Server) handleCrewReleaseLock(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, run := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "crew id required")
		return
	}
	if run != nil {
		if err := run.ForceReleaseCrewLease(id); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	} else {
		if err := eng.Mount().ReleaseLeaseLock(id); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.hub.PublishWorkspace(slot.ID, "lease.updated", map[string]any{"crew_id": id, "action": "released"})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"crew_id": id,
	})
}

// --- Diffs & Safe 1-Click Undo ---

func (s *Server) handleDiffsGet(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	store := slot.snapshotStore()
	indexes, err := store.ListIndexes()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	type diffEntryView struct {
		Path               string         `json:"path"`
		State              snapshot.State `json:"state"`
		CrewID             string         `json:"crew_id,omitempty"`
		PostHash           string         `json:"post_hash,omitempty"`
		ActualHash         string         `json:"actual_hash,omitempty"`
		ExternallyModified bool           `json:"externally_modified"`
		Redacted           bool           `json:"redacted,omitempty"`
		Diff               string         `json:"diff,omitempty"`
	}
	type diffTurnView struct {
		Turn    string          `json:"turn"`
		CrewID  string          `json:"crew_id,omitempty"`
		Created time.Time       `json:"created"`
		Entries []diffEntryView `json:"entries"`
	}

	req := pagination.ParseOffset(r.URL.Query(), 10, 100)
	idxPage := pagination.SliceOffset(indexes, req)

	turns := make([]diffTurnView, 0, len(idxPage.Items))
	for _, idx := range idxPage.Items {
		tv := diffTurnView{
			Turn:    idx.Turn,
			CrewID:  idx.CrewID,
			Created: idx.Created,
			Entries: make([]diffEntryView, 0, len(idx.Entries)),
		}
		for _, e := range idx.Entries {
			dec := eng.Mount().AuthorizePath(e.Path, mount.OpRead, "code")
			if !dec.Allowed {
				tv.Entries = append(tv.Entries, diffEntryView{
					Path:     e.Path,
					State:    e.State,
					CrewID:   e.CrewID,
					PostHash: e.PostHash,
					Redacted: true,
				})
				continue
			}
			extMod, actualHash := store.CheckFileStatus(e.Path, e.PostHash, eng.Workspace)
			before := ""
			if e.Backup != "" {
				if b, berr := store.ReadBackup(e.Backup); berr == nil {
					before = b
				}
			}
			after := ""
			if !dec.IsDir && !dec.IsMissing {
				if cur, _, rerr := tetherctx.SafeReadWorkspaceFileWithMount(eng.Mount(), eng.Workspace, dec.RelPath, 256*1024); rerr == nil {
					after = cur
				}
			}
			tv.Entries = append(tv.Entries, diffEntryView{
				Path:               e.Path,
				State:              e.State,
				CrewID:             e.CrewID,
				PostHash:           e.PostHash,
				ActualHash:         actualHash,
				ExternallyModified: extMod,
				Diff:               preview.Diff(before, after),
			})
		}
		turns = append(turns, tv)
	}

	includeGit := req.Offset == 0 && r.URL.Query().Get("include_git") != "0"
	var gitStatus, gitDiff string
	if includeGit {
		gitStatus, gitDiff = readGitDiffSummary(eng.Workspace, eng.Mount())
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"turns":      turns,
		"page":       idxPage.Meta,
		"git_status": gitStatus,
		"git_diff":   gitDiff,
	})
}

func readGitDiffSummary(workspace string, mountEng *mount.Engine) (statusOut, diffOut string) {
	if !fileExists(filepath.Join(workspace, ".git")) {
		return "", ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	allowedPath := func(rel string) bool {
		if mountEng == nil {
			return true
		}
		rel = strings.TrimSpace(strings.Trim(rel, `"`))
		if rel == "" {
			return true
		}
		return mountEng.AuthorizePath(rel, mount.OpRead, "code").Allowed
	}

	stCmd := exec.CommandContext(ctx, "git", "status", "--short")
	stCmd.Dir = workspace
	if b, err := stCmd.Output(); err == nil {
		var kept []string
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			// Format: "XY path" or "R  old -> new"
			pathPart := strings.TrimSpace(line)
			if len(line) > 3 {
				pathPart = strings.TrimSpace(line[3:])
			}
			if _, after, ok := strings.Cut(pathPart, " -> "); ok {
				if !allowedPath(after) {
					continue
				}
			} else if !allowedPath(pathPart) {
				continue
			}
			kept = append(kept, line)
		}
		statusOut = strings.Join(kept, "\n")
	}
	dfCmd := exec.CommandContext(ctx, "git", "diff", "--no-ext-diff")
	dfCmd.Dir = workspace
	if b, err := dfCmd.Output(); err == nil {
		raw := string(b)
		if mountEng != nil && strings.Contains(raw, "diff --git ") {
			var filtered strings.Builder
			for _, chunk := range strings.Split(raw, "\ndiff --git ") {
				if chunk == "" {
					continue
				}
				fullChunk := chunk
				if !strings.HasPrefix(chunk, "diff --git ") {
					fullChunk = "diff --git " + chunk
				}
				firstLine, _, _ := strings.Cut(fullChunk, "\n")
				fields := strings.Fields(firstLine)
				p := ""
				if len(fields) >= 4 {
					p = strings.TrimPrefix(fields[3], "b/")
				}
				if p != "" && !allowedPath(p) {
					continue
				}
				if filtered.Len() > 0 {
					filtered.WriteByte('\n')
				}
				filtered.WriteString(fullChunk)
			}
			raw = filtered.String()
		}
		const maxDiffBytes = 64 * 1024
		if len(raw) > maxDiffBytes {
			diffOut = raw[:maxDiffBytes] + "\n... [git diff truncated] ..."
		} else {
			diffOut = raw
		}
	}
	return statusOut, diffOut
}

func writeUndoError(w http.ResponseWriter, err error, defaultStatus int, forceConflict bool, fields map[string]any) {
	conflict := forceConflict || errors.Is(err, snapshot.ErrExternalModification)
	status := defaultStatus
	if conflict {
		status = http.StatusConflict
	}
	if fields == nil {
		fields = map[string]any{}
	}
	fields["error"] = err.Error()
	fields["conflict"] = conflict
	writeJSON(w, status, fields)
}

func (s *Server) handleDiffsUndoTurn(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	if active, _ := slot.turnState(); active {
		writeError(w, http.StatusConflict, errTurnAlreadyActive.Error())
		return
	}
	eng, run := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	var req struct {
		Turn  string `json:"turn"`
		Force bool   `json:"force"`
	}
	if err := decodeOptionalJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	store := slot.snapshotStore()
	turn := strings.TrimSpace(req.Turn)
	if turn == "" {
		last, err := store.LastTurn()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if last == "" {
			writeError(w, http.StatusNotFound, "no snapshot turn recorded yet")
			return
		}
		turn = last
	}

	results, err := store.RestoreTurn(turn, eng.Workspace, req.Force)
	if err != nil {
		writeUndoError(w, err, http.StatusInternalServerError, false, map[string]any{
			"turn":    turn,
			"results": results,
		})
		return
	}

	if run != nil && len(results) > 0 {
		run.QueueTailNotice(fmt.Sprintf("User undid turn %s via Web UI (%d file(s))", turn, len(results)))
	}
	slot.invalidateMountCache()
	s.hub.PublishWorkspace(slot.ID, "diff.updated", map[string]any{"turn": turn})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"turn":    turn,
		"results": results,
	})
}

func (s *Server) handleDiffsUndoFile(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	if active, _ := slot.turnState(); active {
		writeError(w, http.StatusConflict, errTurnAlreadyActive.Error())
		return
	}
	eng, run := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	var req struct {
		Turn  string `json:"turn"`
		Path  string `json:"path"`
		Force bool   `json:"force"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	relPath := strings.TrimSpace(req.Path)
	if relPath == "" {
		writeError(w, http.StatusBadRequest, "path is required")
		return
	}

	store := slot.snapshotStore()
	turn := strings.TrimSpace(req.Turn)
	if turn == "" {
		norm := filepath.ToSlash(filepath.Clean(relPath))
		indexes, err := store.ListIndexes()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, idx := range indexes {
			for _, e := range idx.Entries {
				if e.Path == norm || e.Path == relPath {
					turn = idx.Turn
					break
				}
			}
			if turn != "" {
				break
			}
		}
		if turn == "" {
			writeError(w, http.StatusNotFound, fmt.Sprintf("no snapshot found for %q", relPath))
			return
		}
	}

	res, err := store.RestoreFile(turn, relPath, eng.Workspace, req.Force)
	if err != nil {
		writeUndoError(w, err, http.StatusBadRequest, res.Conflict, map[string]any{
			"result": res,
		})
		return
	}

	if run != nil {
		run.QueueTailNotice(fmt.Sprintf("User restored %s from snapshot turn %s via Web UI", res.Path, turn))
	}
	slot.invalidateMountCache()
	s.hub.PublishWorkspace(slot.ID, "diff.updated", map[string]any{"turn": turn, "path": res.Path})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"result": res,
	})
}

func (s *Server) handleDiffsUndoCrew(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	if active, _ := slot.turnState(); active {
		writeError(w, http.StatusConflict, errTurnAlreadyActive.Error())
		return
	}
	eng, run := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	var req struct {
		CrewID string `json:"crew_id"`
		Force  bool   `json:"force"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	crewID := strings.TrimSpace(req.CrewID)
	if crewID == "" {
		writeError(w, http.StatusBadRequest, "crew_id is required")
		return
	}

	store := slot.snapshotStore()
	results, err := store.RestoreCrew(crewID, eng.Workspace, req.Force)
	if err != nil {
		writeUndoError(w, err, http.StatusInternalServerError, false, map[string]any{
			"crew_id": crewID,
			"results": results,
		})
		return
	}

	if run != nil && len(results) > 0 {
		run.QueueTailNotice(fmt.Sprintf("User undid crew %s changes (%d file(s)) via Web UI", crewID, len(results)))
	}
	slot.invalidateMountCache()
	s.hub.PublishWorkspace(slot.ID, "diff.updated", map[string]any{"crew_id": crewID})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"crew_id": crewID,
		"results": results,
	})
}

