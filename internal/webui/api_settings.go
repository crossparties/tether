package webui

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/crossparties/tether/internal/core"
	"github.com/crossparties/tether/internal/doctor"
	"github.com/crossparties/tether/internal/harness"
	"github.com/crossparties/tether/internal/mcp"
	"github.com/crossparties/tether/internal/mount"
	"github.com/crossparties/tether/internal/pagination"
)

// --- Plan, Todos, Tokens & Grants ---

func (s *Server) handlePlanGet(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	text, err := harness.ReadPlanWithMount(eng.Mount(), eng.Workspace)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":    ".tether/PLAN.md",
		"mode":    eng.GetMode(),
		"content": text,
	})
}

func (s *Server) handlePlanPut(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	var req struct {
		Content   string                          `json:"content"`
		Questions []harness.ClarificationQuestion `json:"questions"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	content := req.Content
	if len(req.Questions) > 0 {
		answers := harness.FormatClarificationAnswers(req.Questions)
		if answers != "" {
			if strings.TrimSpace(content) == "" {
				existing, _ := harness.ReadPlanWithMount(eng.Mount(), eng.Workspace)
				content = existing
			}
			if strings.TrimSpace(content) != "" {
				content = strings.TrimRight(content, "\n") + "\n\n" + answers + "\n"
			} else {
				content = answers + "\n"
			}
		}
	}
	if err := harness.WritePlanWithMount(eng.Mount(), eng.Workspace, content); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	s.hub.PublishWorkspace(slot.ID, "plan.updated", map[string]any{
		"bytes": len(content),
		"mode":  eng.GetMode(),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"bytes":   len(content),
		"content": content,
	})
}

func (s *Server) handlePlanStartBuilding(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	_, run := slot.activeState()
	if run == nil {
		writeError(w, http.StatusServiceUnavailable, "runner unavailable")
		return
	}
	var req struct {
		RunCritic bool `json:"run_critic"`
	}
	if err := decodeOptionalJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := run.StartBuilding(r.Context(), req.RunCritic)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.hub.PublishWorkspace(slot.ID, "plan.updated", map[string]any{
		"mode":  res.Mode,
		"ready": res.Ready,
	})
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleTodosList(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	includeCompleted := r.URL.Query().Get("all") != "0"
	req := pagination.ParseOffset(r.URL.Query(), 50, 200)
	page, pendingTotal, completedTotal, err := eng.ListTodosPage(includeCompleted, req)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"todos":           page.Items,
		"page":            page.Meta,
		"pending_total":   pendingTotal,
		"completed_total": completedTotal,
	})
}

func (s *Server) handleTokensGet(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	_, run := slot.activeState()
	if run == nil {
		writeError(w, http.StatusServiceUnavailable, "runner unavailable")
		return
	}
	all := run.AllUsageMetrics()
	if all == nil {
		all = map[string]harness.UsageMetrics{}
	}
	ids := make([]string, 0, len(all))
	for id := range all {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	entries := make([]harness.UsageMetrics, 0, len(ids))
	for _, id := range ids {
		entries = append(entries, all[id])
	}
	mainMetrics := run.UsageMetrics("main")
	writeJSON(w, http.StatusOK, map[string]any{
		"by_usage_id":      all,
		"entries":          entries,
		"main":             mainMetrics,
		"usage_id":         mainMetrics.UsageID,
		"cache_hit_tokens": mainMetrics.CachedTokens,
		"context_window":   run.ContextWindowTokens(),
		"provider":         run.ProviderName(),
		"model":            run.ModelName(),
		"pinned_key_id":    run.PinnedKeyID(),
		"summary":          run.TokensSummary(),
	})
}

func (s *Server) handleGrantsList(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	req := pagination.ParseOffset(r.URL.Query(), 30, 200)
	page, err := eng.ListApprovalGrantsPage(req)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"grants": page.Items,
		"page":   page.Meta,
	})
}

func (s *Server) handleGrantsDelete(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	revoked, err := eng.RevokeApprovalGrants()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked": revoked})
}


func (s *Server) handleSkillsList(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}

	skillsDir := filepath.Join(eng.Workspace, ".agents", "skills")
	if info, err := os.Lstat(filepath.Join(eng.Workspace, ".agents")); err == nil && info.Mode()&os.ModeSymlink != 0 {
		writeError(w, http.StatusForbidden, "refusing symlinked .agents directory")
		return
	}
	if info, err := os.Lstat(skillsDir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		writeError(w, http.StatusForbidden, "refusing symlinked .agents/skills directory")
		return
	}

	type skillView struct {
		Name        string `json:"name"`
		RelPath     string `json:"rel_path"`
		Description string `json:"description,omitempty"`
		Content     string `json:"content"`
		Bytes       int    `json:"bytes"`
	}

	req := pagination.ParseOffset(r.URL.Query(), 30, 200)
	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, http.StatusOK, map[string]any{
				"skills": []skillView{},
				"page":   pagination.NewOffsetMeta(0, req.Limit, req.Offset, 0),
			})
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	m := eng.Mount()
	type skillCandidate struct {
		name          string
		relPath       string
		canonicalPath string
	}
	var candidates []skillCandidate
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := entry.Name()
		if err := mcp.ValidateServerName(name); err != nil {
			continue
		}
		rel := ".agents/skills/" + name + "/SKILL.md"
		if err := rejectSymlinkSegments(eng.Workspace, rel); err != nil {
			continue
		}
		dec := m.AuthorizePath(rel, mount.OpRead, "code")
		if !dec.Allowed || dec.IsDir || dec.IsMissing || !strings.HasPrefix(dec.RelPath, ".agents/skills/") {
			continue
		}
		candidates = append(candidates, skillCandidate{
			name:          name,
			relPath:       dec.RelPath,
			canonicalPath: dec.CanonicalPath,
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].name < candidates[j].name
	})
	candPage := pagination.SliceOffset(candidates, req)
	out := make([]skillView, 0, len(candPage.Items))
	for _, c := range candPage.Items {
		data, rerr := os.ReadFile(c.canonicalPath)
		if rerr != nil {
			continue
		}
		body := string(data)
		out = append(out, skillView{
			Name:        c.name,
			RelPath:     c.relPath,
			Description: parseSkillDescription(body),
			Content:     body,
			Bytes:       len(data),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"skills": out,
		"page":   candPage.Meta,
	})
}

func parseSkillDescription(markdown string) string {
	lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return ""
	}
	for _, line := range lines[1:] {
		t := strings.TrimSpace(line)
		if t == "---" {
			break
		}
		if strings.HasPrefix(strings.ToLower(t), "description:") {
			return strings.Trim(strings.TrimSpace(t[len("description:"):]), `"'`)
		}
	}
	return ""
}

func (s *Server) handleSkillsPut(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	var req struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "." || name == ".." || strings.Contains(name, "..") {
		writeError(w, http.StatusBadRequest, "skill name contains invalid path traversal")
		return
	}
	if err := mcp.ValidateServerName(name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rel := ".agents/skills/" + name + "/SKILL.md"
	if err := rejectSymlinkSegments(eng.Workspace, rel); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	dec := eng.Mount().AuthorizePath(rel, mount.OpWrite, "code")
	if !dec.Allowed {
		writeError(w, http.StatusForbidden, dec.Reason)
		return
	}
	if dec.RelPath != rel {
		writeError(w, http.StatusForbidden, "skill path outside .agents/skills/<name>/SKILL.md")
		return
	}
	if err := os.MkdirAll(filepath.Dir(dec.CanonicalPath), 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := os.WriteFile(dec.CanonicalPath, []byte(req.Content), 0o644); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"name":     name,
		"rel_path": dec.RelPath,
	})
}

func (s *Server) handleMemoryGet(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	query := r.URL.Query()
	kind := strings.ToLower(strings.TrimSpace(query.Get("kind")))
	if kind == "" {
		kind = "both"
	}
	decReq := pagination.ParseOffsetPrefixed(query, "decisions", 30, 200)
	patReq := pagination.ParseOffsetPrefixed(query, "patterns", 30, 200)

	var decPage pagination.OffsetPage[core.Decision]
	var patPage pagination.OffsetPage[core.Pattern]
	var err error
	if kind == "both" || kind == "decisions" {
		decPage, err = eng.ListDecisionsPage(decReq)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	} else {
		decPage.Items = []core.Decision{}
	}
	if kind == "both" || kind == "patterns" {
		patPage, err = eng.ListPatternsPage(patReq)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	} else {
		patPage.Items = []core.Pattern{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"decisions":      decPage.Items,
		"decisions_page": decPage.Meta,
		"patterns":       patPage.Items,
		"patterns_page":  patPage.Meta,
	})
}

func (s *Server) handleMemoryPost(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	var req struct {
		Kind        string `json:"kind"` // "decision" | "pattern"
		Topic       string `json:"topic"`
		Decision    string `json:"decision"`
		Reason      string `json:"reason"`
		PatternType string `json:"pattern_type"`
		Description string `json:"description"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	switch strings.ToLower(strings.TrimSpace(req.Kind)) {
	case "", "decision":
		if strings.TrimSpace(req.Decision) == "" {
			writeError(w, http.StatusBadRequest, "decision is required")
			return
		}
		topic := strings.TrimSpace(req.Topic)
		if topic == "" {
			topic = "architecture"
		}
		if err := eng.AddDecision(topic, strings.TrimSpace(req.Decision), strings.TrimSpace(req.Reason)); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	case "pattern":
		if strings.TrimSpace(req.Description) == "" {
			writeError(w, http.StatusBadRequest, "description is required")
			return
		}
		pt := strings.TrimSpace(req.PatternType)
		if pt == "" {
			pt = "convention"
		}
		if err := eng.AddPattern(pt, strings.TrimSpace(req.Description)); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	default:
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid kind %q (expected decision or pattern)", req.Kind))
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true})
}

func (s *Server) handleMemoryDelete(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}

	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	idStr := strings.TrimSpace(r.URL.Query().Get("id"))
	var id int64
	if idStr != "" {
		parsed, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid id")
			return
		}
		id = parsed
	} else {
		var req struct {
			Kind string `json:"kind"`
			ID   int64  `json:"id"`
		}
		if err := decodeOptionalJSONBody(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if strings.TrimSpace(req.Kind) != "" {
			kind = req.Kind
		}
		id = req.ID
	}
	if id <= 0 {
		writeError(w, http.StatusBadRequest, "positive id required")
		return
	}

	var err error
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "decision":
		err = eng.DeleteDecision(id)
	case "pattern":
		err = eng.DeletePattern(id)
	default:
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid kind %q", kind))
		return
	}
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "memory item not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func globalConfigPath() string {
	return filepath.Join(mcp.DefaultConfigDir(), "config.json")
}

func readGlobalPrefs() map[string]any {
	data, err := os.ReadFile(globalConfigPath())
	if err != nil {
		return map[string]any{}
	}
	var prefs map[string]any
	if err := json.Unmarshal(data, &prefs); err != nil || prefs == nil {
		return map[string]any{}
	}
	return prefs
}

func (s *Server) handleSettingsGet(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, run := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	proj, err := eng.GetAllProjectSettings()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	delete(proj, "api_key")

	resp := map[string]any{
		"mode":             eng.GetMode(),
		"project_settings": proj,
		"global":           readGlobalPrefs(),
	}
	if run != nil {
		resp["provider"] = run.ProviderName()
		resp["model"] = run.ModelName()
		resp["pinned_key_id"] = run.PinnedKeyID()
		resp["context_window"] = run.ContextWindowTokens()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSettingsPut(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, run := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	var req struct {
		Mode            string            `json:"mode"`
		Provider        string            `json:"provider"`
		Model           string            `json:"model"`
		ProjectSettings map[string]string `json:"project_settings"`
		Global          map[string]any    `json:"global"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	nextMode := strings.ToLower(strings.TrimSpace(req.Mode))
	if nextMode != "" && nextMode != "code" && nextMode != "plan" && nextMode != "review" {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid mode %q", req.Mode))
		return
	}

	if run != nil && (strings.TrimSpace(req.Provider) != "" || strings.TrimSpace(req.Model) != "") {
		if _, _, err := run.SwitchProviderAndModel(req.Provider, req.Model); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	if nextMode != "" {
		if err := eng.SetMode(nextMode); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.hub.PublishWorkspace(slot.ID, "plan.updated", map[string]any{"mode": nextMode})
	}

	for k, v := range req.ProjectSettings {
		key := strings.TrimSpace(k)
		if key == "" || strings.EqualFold(key, "api_key") {
			continue
		}
		if err := eng.SetProjectSetting(key, v); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if key == "max_steps" && run != nil {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
				run.SetMaxSteps(n)
			} else {
				run.SetMaxSteps(0)
			}
		}
	}

	if len(req.Global) > 0 {
		cur := readGlobalPrefs()
		maps.Copy(cur, req.Global)
		if err := mcp.WriteSecureJSON(globalConfigPath(), cur); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if v, ok := req.Global["warm_cache_enabled"].(bool); ok {
			s.warmCacheEnabled.Store(v)
		}
		if v, ok := req.Global["max_in_flight_per_key"].(float64); ok && int(v) > 0 && s.keyGate != nil {
			s.keyGate.SetMaxInFlight(int(v))
		}
	}

	s.handleSettingsGet(slot, w, r)
}

func (s *Server) handleDoctorPost(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	var req struct {
		Fix bool `json:"fix"`
	}
	if err := decodeOptionalJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	rep := doctor.Run(eng.Workspace, req.Fix, s.version)
	writeJSON(w, http.StatusOK, rep)
}
