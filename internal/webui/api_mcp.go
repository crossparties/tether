package webui

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/crossparties/tether/internal/mcp"
	"github.com/crossparties/tether/internal/pagination"
)

// --- Customize (/mcp, /skills, /memory), Settings & Doctor ---

func (s *Server) handleMCPList(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, run := slot.activeState()
	reg := slot.activeRegistry()
	if reg == nil {
		writeError(w, http.StatusServiceUnavailable, "mcp registry unavailable")
		return
	}
	masked, err := reg.MaskedView()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if masked == nil {
		masked = []mcp.ExternalMCPConfig{}
	}

	mode := "code"
	if eng != nil {
		mode = eng.GetMode()
	}
	var activeConns []string
	var loadErrs map[string]string
	if run != nil && run.ExternalMCP() != nil {
		activeConns = run.ExternalMCP().ActiveConnections()
		loadErrs = run.ExternalMCP().LoadErrors()
	}
	req := pagination.ParseOffset(r.URL.Query(), 30, 200)
	page := pagination.SliceOffset(masked, req)

	writeJSON(w, http.StatusOK, map[string]any{
		"servers":            page.Items,
		"page":               page.Meta,
		"active_connections": activeConns,
		"load_errors":        loadErrs,
		"serena_suggestion":  mcp.EvaluateSerenaSuggestionWithRegistry(reg, mode, false),
	})
}

type mcpPatchRequest struct {
	Transport      string            `json:"transport"`
	Command        string            `json:"command"`
	Args           []string          `json:"args"`
	Env            map[string]string `json:"env"`
	URL            string            `json:"url"`
	Headers        map[string]string `json:"headers"`
	Enabled        *bool             `json:"enabled"`
	Preset         string            `json:"preset"`
	EnabledTools   []string          `json:"enabled_tools"`
	DisabledTools  []string          `json:"disabled_tools"`
	Scope          string            `json:"scope"`
	ReplaceSecrets bool              `json:"replace_secrets"`
}

func (s *Server) handleMCPCreate(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	reg := slot.activeRegistry()
	if reg == nil {
		writeError(w, http.StatusServiceUnavailable, "mcp registry unavailable")
		return
	}
	var req struct {
		mcp.ExternalMCPConfig
		RequireTest bool `json:"require_test"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Enabled {
		fp := s.mcpConfigFingerprint(reg, req.ExternalMCPConfig, nil, false, false)
		if !slot.isMCPTested(req.Name, fp) {
			writeError(w, http.StatusBadRequest, "test MCP server connection before enabling")
			return
		}
	}

	saved, err := reg.AddServer(req.ExternalMCPConfig)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "already exists") || strings.Contains(err.Error(), "conflicts case-insensitively") {
			status = http.StatusConflict
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, saved.MaskedView())
}

func (s *Server) handleMCPPatch(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	reg := slot.activeRegistry()
	if reg == nil {
		writeError(w, http.StatusServiceUnavailable, "mcp registry unavailable")
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	existing, ok, err := reg.GetServer(name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Sprintf("MCP server %q not found", name))
		return
	}

	var req mcpPatchRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	cfg := mcp.ExternalMCPConfig{
		Name:          existing.Name,
		Scope:         existing.Scope,
		Transport:     req.Transport,
		Command:       req.Command,
		Args:          req.Args,
		Env:           req.Env,
		URL:           req.URL,
		Headers:       req.Headers,
		Preset:        req.Preset,
		EnabledTools:  req.EnabledTools,
		DisabledTools: req.DisabledTools,
	}
	if req.Scope != "" {
		cfg.Scope = req.Scope
	}

	oldFP := s.mcpConfigFingerprint(reg, existing, &existing, false, false)
	candidate := mergeMCPPatchCandidate(existing, req)
	preserveEnv := len(req.Env) > 0 && !req.ReplaceSecrets
	preserveHdr := len(req.Headers) > 0 && !req.ReplaceSecrets
	newFP := s.mcpConfigFingerprint(reg, candidate, &existing, preserveEnv, preserveHdr)

	nextEnabled := existing.Enabled
	if req.Enabled != nil {
		nextEnabled = *req.Enabled
	}
	if nextEnabled && !slot.isMCPTested(existing.Name, newFP) {
		msg := "test MCP server connection before enabling"
		if newFP != oldFP {
			msg = "test modified MCP server connection before enabling"
		}
		writeError(w, http.StatusBadRequest, msg)
		return
	}

	updated, err := reg.UpsertServer(cfg, mcp.SparseUpdate{
		Enabled:           req.Enabled,
		ReplaceAllFields:  false,
		ReplaceAllSecrets: req.ReplaceSecrets,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if newFP != oldFP && !slot.isMCPTested(existing.Name, newFP) {
		slot.clearMCPTested(existing.Name)
	}
	if _, run := slot.activeState(); run != nil && run.ExternalMCP() != nil {
		_ = run.ExternalMCP().Disconnect(existing.Name)
	}
	writeJSON(w, http.StatusOK, updated.MaskedView())
}

func (s *Server) handleMCPDelete(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	reg := slot.activeRegistry()
	if reg == nil {
		writeError(w, http.StatusServiceUnavailable, "mcp registry unavailable")
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	scope := strings.TrimSpace(r.URL.Query().Get("scope"))
	if err := reg.RemoveServer(name, scope); err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	slot.clearMCPTested(name)
	if _, run := slot.activeState(); run != nil && run.ExternalMCP() != nil {
		_ = run.ExternalMCP().Disconnect(name)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": name})
}

func (s *Server) handleMCPTest(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	reg := slot.activeRegistry()
	if reg == nil {
		writeError(w, http.StatusServiceUnavailable, "mcp registry unavailable")
		return
	}
	var req mcp.ExternalMCPConfig
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	mgr := mcp.NewClientManagerFromRegistry(reg)
	defer func() { _ = mgr.Close() }()

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	var res mcp.ServerTestResult
	var err error
	var testedFP string
	if strings.TrimSpace(req.Command) != "" || strings.TrimSpace(req.URL) != "" {
		res, err = mgr.TestServerConfig(ctx, req)
		if err == nil && res.OK {
			var existingPtr *mcp.ExternalMCPConfig
			if existing, ok, gerr := reg.GetServer(req.Name); gerr == nil && ok {
				existingPtr = &existing
			}
			testedFP = s.mcpConfigFingerprint(reg, req, existingPtr, false, false)
		}
	} else if strings.TrimSpace(req.Name) != "" {
		res, err = mgr.TestServer(ctx, req.Name)
		if err == nil && res.OK {
			if existing, ok, gerr := reg.GetServer(res.Name); gerr == nil && ok {
				testedFP = s.mcpConfigFingerprint(reg, existing, &existing, false, false)
			}
		}
	} else {
		writeError(w, http.StatusBadRequest, "name, command, or url required")
		return
	}

	if err != nil && !res.OK {
		if strings.Contains(err.Error(), "not found") {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusBadGateway, res)
		return
	}
	if res.OK && strings.TrimSpace(res.Name) != "" && testedFP != "" {
		slot.setMCPTested(res.Name, testedFP)
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleMCPImport(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	reg := slot.activeRegistry()
	if reg == nil {
		writeError(w, http.StatusServiceUnavailable, "mcp registry unavailable")
		return
	}
	var req struct {
		Source string `json:"source"`
		Scope  string `json:"scope"`
	}
	if err := decodeOptionalJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Source) == "" {
		req.Source = "all"
	}
	if strings.TrimSpace(req.Scope) == "" {
		req.Scope = mcp.ScopeGlobal
	}
	res, err := reg.ImportFromIDE(req.Source, req.Scope)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleMCPToggle(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	reg := slot.activeRegistry()
	if reg == nil {
		writeError(w, http.StatusServiceUnavailable, "mcp registry unavailable")
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	existing, ok, err := reg.GetServer(name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Sprintf("MCP server %q not found", name))
		return
	}

	var req struct {
		Enabled     *bool `json:"enabled"`
		RequireTest bool  `json:"require_test"`
	}
	if err := decodeOptionalJSONBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	nextEnabled := !existing.Enabled
	if req.Enabled != nil {
		nextEnabled = *req.Enabled
	}
	if nextEnabled {
		fp := s.mcpConfigFingerprint(reg, existing, &existing, false, false)
		if !slot.isMCPTested(existing.Name, fp) {
			writeError(w, http.StatusBadRequest, "test MCP server connection before enabling")
			return
		}
	}

	updated, err := reg.SetServerEnabled(existing.Name, nextEnabled)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, run := slot.activeState(); run != nil && run.ExternalMCP() != nil {
		_ = run.ExternalMCP().Disconnect(existing.Name)
	}
	writeJSON(w, http.StatusOK, updated.MaskedView())
}

func (s *Server) handleMCPResync(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	_, run := slot.activeState()
	if run == nil {
		writeError(w, http.StatusServiceUnavailable, "no active session runner")
		return
	}
	rep, err := run.ResyncMCP(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if rep.Changed {
		run.QueueTailNotice(fmt.Sprintf("MCP resynced from Web UI: %d active tool(s).", len(rep.ActiveTools)))
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) isMCPTested(name, fingerprint string) bool {
	return s.defaultSlot().isMCPTested(name, fingerprint)
}

func (s *Server) setMCPTested(name, fingerprint string) {
	s.defaultSlot().setMCPTested(name, fingerprint)
}

func (s *Server) clearMCPTested(name string) {
	s.defaultSlot().clearMCPTested(name)
}

func (s *Server) clearAllMCPTested() {
	s.defaultSlot().clearAllMCPTested()
}

func mergeMCPPatchCandidate(existing mcp.ExternalMCPConfig, req mcpPatchRequest) mcp.ExternalMCPConfig {
	merged := mcp.ExternalMCPConfig{
		Name:      existing.Name,
		Scope:     existing.Scope,
		Transport: strings.TrimSpace(req.Transport),
		Command:   req.Command,
		Args:      req.Args,
		Env:       req.Env,
		URL:       req.URL,
		Headers:   req.Headers,
		Preset:    req.Preset,
	}
	if strings.TrimSpace(req.Scope) != "" {
		merged.Scope = req.Scope
	}
	if merged.Transport == "" {
		merged.Transport = existing.Transport
	}
	if merged.Command == "" && merged.URL == "" {
		merged.Command = existing.Command
		if merged.Args == nil {
			merged.Args = existing.Args
		}
		merged.URL = existing.URL
	} else if merged.Command != "" && merged.Args == nil && existing.Command == merged.Command {
		merged.Args = existing.Args
	}
	if merged.Env == nil {
		merged.Env = existing.Env
	}
	if merged.Headers == nil {
		merged.Headers = existing.Headers
	}
	return merged
}

func (s *Server) mcpConfigFingerprint(reg *mcp.ClientRegistry, cfg mcp.ExternalMCPConfig, existing *mcp.ExternalMCPConfig, preserveEnvOmitted, preserveHdrOmitted bool) string {
	scope := strings.ToLower(strings.TrimSpace(cfg.Scope))
	if scope == "" && existing != nil {
		scope = strings.ToLower(strings.TrimSpace(existing.Scope))
	}
	if scope == "" {
		scope = mcp.ScopeProject
	}

	transport := strings.ToLower(strings.TrimSpace(cfg.Transport))
	if transport == "streamable-http" || transport == "streamable_http" {
		transport = mcp.TransportHTTP
	}
	if transport == "" {
		switch {
		case strings.TrimSpace(cfg.Command) != "":
			transport = mcp.TransportStdio
		case strings.TrimSpace(cfg.URL) != "":
			lowerURL := strings.ToLower(strings.TrimSpace(cfg.URL))
			if strings.HasSuffix(lowerURL, "/sse") || strings.Contains(lowerURL, "/sse?") {
				transport = mcp.TransportSSE
			} else {
				transport = mcp.TransportHTTP
			}
		}
	}

	var existingResolved mcp.ExternalMCPConfig
	if existing != nil && reg != nil {
		existingResolved, _ = reg.ResolveRuntimeSecrets(*existing)
	}
	var exEnvRaw, exHeadersRaw, exEnvRes, exHeadersRes map[string]string
	if existing != nil {
		exEnvRaw = existing.Env
		exHeadersRaw = existing.Headers
		exEnvRes = existingResolved.Env
		exHeadersRes = existingResolved.Headers
	}
	envMap := resolveMCPMapForFingerprint(cfg.Env, exEnvRaw, exEnvRes, preserveEnvOmitted, false)
	hdrMap := resolveMCPMapForFingerprint(cfg.Headers, exHeadersRaw, exHeadersRes, preserveHdrOmitted, true)

	h := sha256.New()
	writeField := func(s string) {
		_, _ = fmt.Fprintf(h, "%d:%s\x00", len(s), s)
	}
	writeField(scope)
	writeField(transport)
	writeField(strings.TrimSpace(cfg.Command))
	writeField(fmt.Sprintf("%d", len(cfg.Args)))
	for _, a := range cfg.Args {
		writeField(a)
	}
	writeField(strings.TrimSpace(cfg.URL))

	writeSortedMap := func(m map[string]string) {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		writeField(fmt.Sprintf("%d", len(keys)))
		for _, k := range keys {
			writeField(k)
			writeField(m[k])
		}
	}
	writeSortedMap(envMap)
	writeSortedMap(hdrMap)
	return hex.EncodeToString(h.Sum(nil))
}

func resolveMCPMapForFingerprint(incoming, existingRaw, existingResolved map[string]string, preserveOmitted, isHeader bool) map[string]string {
	out := make(map[string]string)
	cleared := make(map[string]bool)
	lookupExisting := func(k string) (string, bool) {
		if existingResolved == nil {
			return "", false
		}
		if v, ok := existingResolved[k]; ok {
			return v, true
		}
		if isHeader {
			for ek, ev := range existingResolved {
				if strings.EqualFold(ek, k) {
					return ev, true
				}
			}
		}
		return "", false
	}
	isSecretPlaceholder := func(v string) bool {
		return strings.HasPrefix(strings.TrimSpace(v), "${TETHER_SECRET:")
	}

	for rawK, v := range incoming {
		k := strings.TrimSpace(rawK)
		if k == "" {
			continue
		}
		switch {
		case v == mcp.SecretMask || isSecretPlaceholder(v):
			if prev, ok := lookupExisting(k); ok {
				out[k] = prev
			} else {
				out[k] = v
			}
		case v == "":
			isSecret := mcp.IsSecretEnvKey(k)
			if isHeader {
				isSecret = mcp.IsSecretHeaderKey(k)
			}
			if isSecret || (existingRaw != nil && isSecretPlaceholder(existingRaw[k])) {
				cleared[k] = true
			} else {
				out[k] = ""
			}
		default:
			out[k] = v
		}
	}

	if preserveOmitted && existingRaw != nil {
		for k, origV := range existingRaw {
			if _, ok := out[k]; ok || cleared[k] {
				continue
			}
			isSecret := mcp.IsSecretEnvKey(k)
			if isHeader {
				isSecret = mcp.IsSecretHeaderKey(k)
			}
			if isSecret || isSecretPlaceholder(origV) {
				if prev, ok := lookupExisting(k); ok {
					out[k] = prev
				}
			}
		}
	}
	return out
}
