package webui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tetherctx "github.com/crossparties/tether/internal/context"
	"github.com/crossparties/tether/internal/harness"
	"github.com/crossparties/tether/internal/mcp"
	"github.com/crossparties/tether/internal/mount"
	"github.com/crossparties/tether/internal/pagination"
)

const secretMask = mcp.SecretMask

// --- Auth & Health ---

func (s *Server) handleHealth(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	ws := ""
	mode := ""
	schemaWarning := ""
	if eng != nil {
		ws = eng.Workspace
		mode = eng.GetMode()
		schemaWarning = eng.SchemaWarning
	}
	resp := map[string]any{
		"ok":        true,
		"status":    "ok",
		"version":   s.version,
		"workspace": ws,
		"mode":      mode,
	}
	if schemaWarning != "" {
		resp["schema_warning"] = schemaWarning
	}
	writeJSON(w, http.StatusOK, resp)
}

// --- Setup, Keys & Project ---

type maskedKeyView struct {
	ID        string                  `json:"id"`
	Provider  string                  `json:"provider"`
	Label     string                  `json:"label,omitempty"`
	BaseURL   string                  `json:"base_url,omitempty"`
	Model     string                  `json:"model,omitempty"`
	Priority  int                     `json:"priority"`
	Enabled   bool                    `json:"enabled"`
	HasKey    bool                    `json:"has_key"`
	MaskedKey string                  `json:"masked_key,omitempty"`
	Pinned    bool                    `json:"pinned,omitempty"`
	Health    *harness.KeyHealthEntry `json:"health,omitempty"`
}

func buildMaskedKeys(run *harness.Runner) []maskedKeyView {
	creds, _ := harness.LoadAllCredentials()
	var pool *harness.KeyPool
	pinned := ""
	if run != nil {
		pool = run.KeyPool()
		pinned = run.PinnedKeyID()
	}

	providers := make([]string, 0, len(creds))
	for p := range creds {
		providers = append(providers, p)
	}
	sort.Strings(providers)

	var out []maskedKeyView
	for _, p := range providers {
		for _, e := range creds[p] {
			view := maskedKeyView{
				ID:       e.ID,
				Provider: p,
				Label:    e.Label,
				BaseURL:  e.BaseURL,
				Model:    e.Model,
				Priority: e.Priority,
				Enabled:  e.Enabled,
				HasKey:   strings.TrimSpace(e.APIKey) != "",
				Pinned:   pinned != "" && pinned == e.ID,
			}
			if view.HasKey {
				view.MaskedKey = secretMask
			}
			if pool != nil {
				if h, ok := pool.HealthOf(e.ID); ok {
					hc := h
					view.Health = &hc
				}
			}
			out = append(out, view)
		}
	}
	return out
}

func (s *Server) handleSetupStatus(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, run := slot.activeState()
	reg := slot.activeRegistry()

	keys := buildMaskedKeys(run)
	hasGlobalKeys := false
	for _, k := range keys {
		if k.Enabled && (k.HasKey || k.Provider == "ollama") {
			hasGlobalKeys = true
			break
		}
	}
	if !hasGlobalKeys && run != nil && run.HasConfiguredAPIKey() {
		hasGlobalKeys = true
	}

	ws := ""
	mode := "code"
	branch := ""
	var settings map[string]string
	if eng != nil {
		ws = eng.Workspace
		mode = eng.GetMode()
		branch = eng.Branch
		settings, _ = eng.GetAllProjectSettings()
		delete(settings, "api_key")
	}

	hasTetherDir := ws != "" && fileExists(filepath.Join(ws, ".tether", "session.db"))
	hasIgnore := ws != "" && (fileExists(filepath.Join(ws, ".tether", "ignore")) || fileExists(filepath.Join(ws, ".tetherignore")))
	hasGitignore := ws != "" && fileExists(filepath.Join(ws, ".gitignore"))
	serena := mcp.EvaluateSerenaSuggestionWithRegistry(reg, mode, false)

	activeProv := ""
	activeModel := ""
	pinnedKey := ""
	if run != nil && hasGlobalKeys {
		activeProv = run.ProviderName()
		activeModel = run.ModelName()
		pinnedKey = run.PinnedKeyID()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"headless":          IsHeadlessEnvironment(),
		"has_global_keys":   hasGlobalKeys,
		"keys":              keys,
		"presets":           harness.ListProviderPresets(),
		"active_provider":   activeProv,
		"active_model":      activeModel,
		"pinned_key_id":     pinnedKey,
		"workspace":         ws,
		"branch":            branch,
		"mode":              mode,
		"project_ready":     hasTetherDir && hasIgnore,
		"has_tether_dir":    hasTetherDir,
		"has_ignore":        hasIgnore,
		"has_gitignore":     hasGitignore,
		"project_settings":  settings,
		"serena_suggestion": serena,
	})
}

func (s *Server) handleKeysProbe(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, run := slot.activeState()

	var req struct {
		Provider string `json:"provider"`
		APIKey   string `json:"api_key"`
		BaseURL  string `json:"base_url"`
		Model    string `json:"model"`
	}
	if err := decodeOptionalJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	if strings.TrimSpace(req.Provider) != "" {
		prov := strings.ToLower(strings.TrimSpace(req.Provider))
		tempPool := harness.NewKeyPoolWithCandidates(eng, nil, []harness.KeyCandidate{{
			Provider: prov,
			Entry: harness.ProviderKeyEntry{
				Label:    prov,
				APIKey:   strings.TrimSpace(req.APIKey),
				BaseURL:  strings.TrimSpace(req.BaseURL),
				Model:    strings.TrimSpace(req.Model),
				Priority: 1,
				Enabled:  true,
			},
		}})
		results := tempPool.ProbeAll(ctx)
		writeJSON(w, http.StatusOK, map[string]any{
			"results": results,
		})
		return
	}

	if run == nil {
		writeError(w, http.StatusServiceUnavailable, "runner unavailable")
		return
	}
	pool := run.KeyPool()
	if pool == nil {
		pool = harness.NewKeyPool(eng, nil)
	}
	results := pool.ProbeAll(ctx)
	writeJSON(w, http.StatusOK, map[string]any{
		"results": results,
		"summary": run.ListKeysSummary(),
	})
}

func (s *Server) handleKeysPut(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	_, run := slot.activeState()

	var req struct {
		Provider string                     `json:"provider"`
		APIKey   string                     `json:"api_key"`
		Label    string                     `json:"label"`
		BaseURL  string                     `json:"base_url"`
		Model    string                     `json:"model"`
		Priority int                        `json:"priority"`
		Enabled  *bool                      `json:"enabled"`
		Entries  []harness.ProviderKeyEntry `json:"entries"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	prov := strings.ToLower(strings.TrimSpace(req.Provider))
	if prov == "" {
		writeError(w, http.StatusBadRequest, "provider is required")
		return
	}

	existingCreds, err := harness.LoadAllCredentials()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	existingByID := make(map[string]harness.ProviderKeyEntry)
	for _, e := range existingCreds[prov] {
		existingByID[e.ID] = e
	}

	if req.Entries != nil {
		merged := make([]harness.ProviderKeyEntry, 0, len(req.Entries))
		for _, e := range req.Entries {
			if strings.TrimSpace(e.APIKey) == secretMask {
				if prev, ok := existingByID[strings.TrimSpace(e.ID)]; ok {
					e.APIKey = prev.APIKey
				} else {
					writeError(w, http.StatusBadRequest, fmt.Sprintf("cannot preserve masked key for unknown id %q", e.ID))
					return
				}
			}
			merged = append(merged, e)
		}
		if err := harness.SaveProviderKeys(prov, merged); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	} else {
		key := strings.TrimSpace(req.APIKey)
		if key == "" && prov != "ollama" {
			writeError(w, http.StatusBadRequest, "api_key or entries is required")
			return
		}
		if key == secretMask {
			writeError(w, http.StatusBadRequest, "provide a concrete api_key or entries[] with existing key id")
			return
		}
		if req.BaseURL != "" || req.Model != "" || req.Label != "" || req.Priority > 0 || req.Enabled != nil {
			enabled := true
			if req.Enabled != nil {
				enabled = *req.Enabled
			}
			prio := req.Priority
			if prio <= 0 {
				prio = 1
			}
			entries := append([]harness.ProviderKeyEntry{{
				Label:    req.Label,
				APIKey:   key,
				BaseURL:  req.BaseURL,
				Model:    req.Model,
				Priority: prio,
				Enabled:  enabled,
			}}, existingCreds[prov]...)
			if err := harness.SaveProviderKeys(prov, entries); err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
		} else if err := harness.SaveAPIKey(prov, key); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	if run != nil {
		_ = run.ReloadKeyPool()
		if s.keyGate != nil {
			run.SetKeyGate(s.keyGate)
		}
		if strings.EqualFold(run.ProviderName(), prov) && strings.TrimSpace(req.Model) != "" {
			_, _ = run.SwitchModel(req.Model)
		}
	}
	s.reloadSiblingKeyPools(slot.ID)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"provider": prov,
		"keys":     buildMaskedKeys(run),
	})
}

func (s *Server) handleProjectGet(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, run := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	reg := slot.activeRegistry()
	settings, _ := eng.GetAllProjectSettings()
	delete(settings, "api_key")
	kbStats, _ := eng.KBStatus()
	mode := eng.GetMode()

	resp := map[string]any{
		"workspace_id":      slot.ID,
		"workspace":         eng.Workspace,
		"branch":            eng.Branch,
		"session_id":        eng.SessionID,
		"mode":              mode,
		"settings":          settings,
		"kb_stats":          kbStats,
		"has_tether_dir":    fileExists(filepath.Join(eng.Workspace, ".tether", "session.db")),
		"has_ignore_file":   fileExists(filepath.Join(eng.Workspace, ".tether", "ignore")) || fileExists(filepath.Join(eng.Workspace, ".tetherignore")),
		"serena_suggestion": mcp.EvaluateSerenaSuggestionWithRegistry(reg, mode, false),
	}
	if run != nil {
		resp["provider"] = run.ProviderName()
		resp["model"] = run.ModelName()
		resp["pinned_key_id"] = run.PinnedKeyID()
		resp["thread_id"] = run.ThreadID()
	}
	turnActive, activeTurnID, activePrompt, turnAct := slot.turnSnapshot()
	resp["turn_active"] = turnActive
	resp["active_turn_id"] = activeTurnID
	resp["active_prompt"] = activePrompt
	resp["turn_activity"] = turnAct
	resp["pending_approvals"] = slot.listPendingApprovals()
	writeJSON(w, http.StatusOK, resp)
}

func expandUserHome(raw string) string {
	if raw == "~" || strings.HasPrefix(raw, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			if raw == "~" {
				return home
			}
			return filepath.Join(home, raw[2:])
		}
	}
	return raw
}

func (s *Server) handleProjectOpen(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
		Init bool   `json:"init"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slot, err := s.openWorkspaceSlot(req.Path, req.Init, true)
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
		if strings.Contains(err.Error(), "shutting down") {
			writeError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Render project response for the newly opened/focused slot.
	s.handleProjectGet(slot, w, r)
}

func (s *Server) handleProjectBrowse(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	raw := strings.TrimSpace(r.URL.Query().Get("path"))
	if raw == "" {
		if eng != nil && eng.Workspace != "" {
			raw = eng.Workspace
		} else if home, err := os.UserHomeDir(); err == nil {
			raw = home
		} else {
			raw = "."
		}
	}
	raw = expandUserHome(raw)
	abs, err := filepath.Abs(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	type browseEntry struct {
		Name            string `json:"name"`
		Path            string `json:"path"`
		IsTetherProject bool   `json:"is_tether_project"`
		IsGitRepo       bool   `json:"is_git_repo"`
	}
	var out []browseEntry
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		full := filepath.Join(abs, entry.Name())
		out = append(out, browseEntry{
			Name:            entry.Name(),
			Path:            full,
			IsTetherProject: fileExists(filepath.Join(full, ".tether", "session.db")),
			IsGitRepo:       fileExists(filepath.Join(full, ".git")),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	parent := filepath.Dir(abs)
	if parent == abs {
		parent = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"current": abs,
		"parent":  parent,
		"entries": out,
	})
}

// --- Mounts, Files & Ignore ---

func filterMountedByQuery(items []mountedFileView, q string) []mountedFileView {
	if q == "" {
		return items
	}
	out := make([]mountedFileView, 0, min(len(items), 64))
	for _, it := range items {
		if strings.Contains(strings.ToLower(it.RelPath), q) {
			out = append(out, it)
		}
	}
	return out
}

func (s *Server) handleMountsList(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	m := eng.Mount()
	query := r.URL.Query()
	q := strings.ToLower(strings.TrimSpace(query.Get("q")))
	scope := strings.ToLower(strings.TrimSpace(query.Get("scope")))
	if scope == "" {
		scope = "both"
	}
	forceRefresh := query.Get("refresh") == "1"

	filesReq := pagination.ParseOffset(query, 100, 500)
	unmountedReq := pagination.ParseOffsetPrefixed(query, "unmounted", 100, 500)

	allMounted, allUnmounted, leases := slot.cachedMountWalk(eng, forceRefresh)
	filteredMounted := filterMountedByQuery(allMounted, q)
	filteredUnmounted := filterMountedByQuery(allUnmounted, q)

	var filesPage pagination.OffsetPage[mountedFileView]
	var unmountedPage pagination.OffsetPage[mountedFileView]
	switch scope {
	case "mounted":
		filesPage = pagination.SliceOffset(filteredMounted, filesReq)
		unmountedPage = pagination.OffsetPage[mountedFileView]{
			Items: []mountedFileView{},
			Meta:  pagination.NewOffsetMeta(len(filteredUnmounted), unmountedReq.Limit, unmountedReq.Offset, 0),
		}
	case "unmounted":
		filesPage = pagination.OffsetPage[mountedFileView]{
			Items: []mountedFileView{},
			Meta:  pagination.NewOffsetMeta(len(filteredMounted), filesReq.Limit, filesReq.Offset, 0),
		}
		unmountedPage = pagination.SliceOffset(filteredUnmounted, unmountedReq)
	default:
		filesPage = pagination.SliceOffset(filteredMounted, filesReq)
		unmountedPage = pagination.SliceOffset(filteredUnmounted, unmountedReq)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"workspace":        eng.Workspace,
		"mode":             eng.GetMode(),
		"files":            filesPage.Items,
		"files_page":       filesPage.Meta,
		"unmounted_files":  unmountedPage.Items,
		"unmounted_page":   unmountedPage.Meta,
		"leases":           leases,
		"builtin_patterns": mount.BuiltinSecretPatterns(),
		"custom_rules":     m.CustomRules(),
	})
}

func (s *Server) handleMountsModePatch(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	var req struct {
		Path       string           `json:"path"`
		AccessMode mount.AccessMode `json:"access_mode"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := rejectSymlinkSegments(eng.Workspace, req.Path); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	relSlash, _, isOutside, err := mount.ResolveWithinWorkspace(req.Path, eng.Workspace)
	if err != nil || isOutside {
		writeError(w, http.StatusForbidden, "path escapes workspace")
		return
	}
	if mount.IsInternalSubstrateRel(relSlash) {
		writeError(w, http.StatusForbidden, fmt.Sprintf("cannot override internal substrate path %q", relSlash))
		return
	}
	if rRule, secret := mount.MatchesBuiltinSecret(relSlash); secret {
		if req.AccessMode == mount.AccessRW {
			writeError(w, http.StatusForbidden, fmt.Sprintf("cannot downgrade built-in secret path %q (%s) to unguarded rw; mount as guarded or ro instead", relSlash, rRule.Pattern))
			return
		}
	}

	if err := eng.Mount().SetMountedMode(relSlash, req.AccessMode, "manual"); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.AccessMode == mount.AccessIgnored {
		_, _ = eng.ReconcileKB(func(p string) bool {
			return !eng.Mount().AuthorizePath(p, mount.OpRead, "code").Allowed
		})
	}
	slot.invalidateMountCache()
	s.hub.PublishWorkspace(slot.ID, "mount.updated", map[string]any{
		"path":        relSlash,
		"access_mode": req.AccessMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"path":        relSlash,
		"access_mode": req.AccessMode,
	})
}

func (s *Server) handleFileContent(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if rawPath == "" {
		writeError(w, http.StatusBadRequest, "path query parameter required")
		return
	}
	if err := rejectSymlinkSegments(eng.Workspace, rawPath); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}

	dec := eng.Mount().AuthorizePath(rawPath, mount.OpRead, eng.GetMode())
	if !dec.Allowed {
		writeError(w, http.StatusForbidden, dec.Reason)
		return
	}
	if dec.IsDir {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("%q is a directory", dec.RelPath))
		return
	}
	if dec.IsMissing {
		writeError(w, http.StatusNotFound, fmt.Sprintf("file %q not found", dec.RelPath))
		return
	}

	const maxBytes = 512 * 1024
	content, cleanRel, err := tetherctx.SafeReadWorkspaceFileWithMount(eng.Mount(), eng.Workspace, dec.RelPath, maxBytes)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	info, _ := os.Stat(dec.CanonicalPath)
	var size int64
	if info != nil {
		size = info.Size()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":        cleanRel,
		"access_mode": dec.AccessMode,
		"content":     content,
		"size_bytes":  size,
		"truncated":   size > maxBytes,
	})
}

func (s *Server) handleIgnoreGet(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	srcPath, exists, rules, errs := mount.InspectIgnoreFile(eng.Workspace)
	content := ""
	if srcPath != "" {
		if raw, err := os.ReadFile(srcPath); err == nil {
			content = string(raw)
		}
	}
	var errMsgs []string
	for _, err := range errs {
		errMsgs = append(errMsgs, err.Error())
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"source_path":      srcPath,
		"exists":           exists,
		"content":          content,
		"builtin_patterns": mount.BuiltinSecretPatterns(),
		"custom_rules":     rules,
		"parse_errors":     errMsgs,
	})
}

func (s *Server) handleIgnorePost(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	var req struct {
		Content *string      `json:"content"`
		Rules   []mount.Rule `json:"rules"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	rules := req.Rules
	if req.Content != nil {
		parsed, errs := mount.ParseIgnoreContent(*req.Content)
		if len(errs) > 0 {
			msgs := make([]string, len(errs))
			for i, e := range errs {
				msgs[i] = e.Error()
			}
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error":        strings.Join(msgs, "; "),
				"parse_errors": msgs,
			})
			return
		}
		rules = parsed
	}

	m := eng.Mount()
	if err := m.SaveCustomRules(rules); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	purged, recErr := eng.ReconcileKB(func(relPath string) bool {
		return !m.AuthorizePath(relPath, mount.OpRead, "code").Allowed
	})
	if recErr != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("saved ignore rules, but KB reconcile failed: %v", recErr))
		return
	}

	slot.invalidateMountCache()
	s.hub.PublishWorkspace(slot.ID, "mount.updated", map[string]any{
		"ignore_updated": true,
		"purged_kb":      purged,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"custom_rules": m.CustomRules(),
		"purged_kb":    purged,
	})
}

func (s *Server) handleIgnoreTest(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	var req struct {
		Pattern string       `json:"pattern"`
		Content string       `json:"content"`
		Rules   []mount.Rule `json:"rules"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	var res mount.SimulationResult
	var err error
	switch {
	case strings.TrimSpace(req.Pattern) != "":
		res, err = mount.SimulateRule(eng.Workspace, req.Pattern)
	case strings.TrimSpace(req.Content) != "":
		parsed, errs := mount.ParseIgnoreContent(req.Content)
		res, err = mount.SimulateIgnoreRules(eng.Workspace, parsed)
		for _, pe := range errs {
			res.InvalidPatterns = append(res.InvalidPatterns, pe.Error())
		}
	default:
		res, err = mount.SimulateIgnoreRules(eng.Workspace, req.Rules)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleIgnoreConvertGitignore(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	var req struct {
		Apply bool `json:"apply"`
	}
	if err := decodeOptionalJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	converted, skipped, err := mount.ConvertGitignoreToTetherIgnore(eng.Workspace)
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, ".gitignore not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	purged := 0
	if req.Apply {
		rules, _ := mount.ParseIgnoreContent(converted)
		if err := eng.Mount().SaveCustomRules(rules); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		purged, _ = eng.ReconcileKB(func(relPath string) bool {
			return !eng.Mount().AuthorizePath(relPath, mount.OpRead, "code").Allowed
		})
		s.hub.PublishWorkspace(slot.ID, "mount.updated", map[string]any{
			"ignore_updated": true,
			"purged_kb":      purged,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"converted": converted,
		"skipped":   skipped,
		"applied":   req.Apply,
		"purged_kb": purged,
	})
}

