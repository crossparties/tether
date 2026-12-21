package harness

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/crossparties/tether/internal/mcp"
)

const defaultMCPResyncTimeout = 30 * time.Second

// MCPResyncReport summarizes the result of reconciling live MCP connections and
// the active session's tool schema against global + project mcp.json registries.
type MCPResyncReport struct {
	ConfiguredCount int               `json:"configured_count"`
	EnabledServers  []string          `json:"enabled_servers"`
	DisabledServers []string          `json:"disabled_servers,omitempty"`
	ConnectedNew    []string          `json:"connected_new,omitempty"`
	Disconnected    []string          `json:"disconnected,omitempty"`
	ActiveTools     []string          `json:"active_tools"`
	AddedTools      []string          `json:"added_tools,omitempty"`
	RemovedTools    []string          `json:"removed_tools,omitempty"`
	Changed         bool              `json:"changed"`
	LoadErrors      map[string]string `json:"load_errors,omitempty"`
}

// ResyncMCP incrementally reconciles external MCP servers against mcp.json without
// clearing conversation history:
//   - Existing connected servers whose transport config is unchanged stay connected.
//   - Newly enabled servers are lazily spawned, handshaked, and added to session tools.
//   - Disabled or removed servers are disconnected and removed from session tools.
//   - If the resulting external tool set is unchanged, frozenTools is left untouched
//     so provider KV prompt caches stay warm.
func (r *Runner) ResyncMCP(ctx context.Context) (MCPResyncReport, error) {
	var rep MCPResyncReport
	if r == nil {
		return rep, nil
	}

	r.mu.RLock()
	extMgr := r.extMCP
	depth := r.depth
	sameProv := r.sameProviderCrew
	roCrew := r.readOnlyCrew
	r.mu.RUnlock()

	if extMgr == nil || !(depth == 0 || sameProv || roCrew) {
		return rep, nil
	}

	if ctx == nil {
		ctx = context.Background()
	}
	syncCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		syncCtx, cancel = context.WithTimeout(ctx, defaultMCPResyncTimeout)
		defer cancel()
	}

	syncRes, err := extMgr.SyncEnabledTools(syncCtx)
	if err != nil {
		return rep, err
	}

	r.mu.Lock()
	nextTools, nextExtMap := r.buildSessionToolsLocked(syncRes.Tools)
	added, removed, changed := diffExternalTools(r.frozenExtTools, nextExtMap)
	if len(r.frozenTools) == 0 || changed {
		r.frozenTools = nextTools
		r.frozenExtTools = nextExtMap
		r.syncHooksReadOnlyExternalToolsLocked()
	}
	activeTools := sortedExternalToolNames(r.frozenExtTools)
	r.mu.Unlock()

	rep = MCPResyncReport{
		ConfiguredCount: syncRes.ConfiguredCount,
		EnabledServers:  syncRes.EnabledServers,
		DisabledServers: syncRes.DisabledServers,
		ConnectedNew:    syncRes.ConnectedNew,
		Disconnected:    syncRes.Disconnected,
		ActiveTools:     activeTools,
		AddedTools:      added,
		RemovedTools:    removed,
		Changed:         changed,
		LoadErrors:      syncRes.LoadErrors,
	}
	return rep, nil
}

// MCPStatusSnapshot returns a read-only view of configured MCP servers, active
// session MCP tools, and any recent load errors without spawning subprocesses.
func (r *Runner) MCPStatusSnapshot() MCPResyncReport {
	var rep MCPResyncReport
	if r == nil {
		return rep
	}
	r.mu.RLock()
	extMgr := r.extMCP
	activeTools := sortedExternalToolNames(r.frozenExtTools)
	r.mu.RUnlock()

	rep.ActiveTools = activeTools
	if extMgr == nil {
		return rep
	}
	if reg := extMgr.Registry(); reg != nil {
		if servers, err := reg.ListServers(); err == nil {
			rep.ConfiguredCount = len(servers)
			for _, s := range servers {
				if s.Enabled {
					rep.EnabledServers = append(rep.EnabledServers, s.Name)
				} else {
					rep.DisabledServers = append(rep.DisabledServers, s.Name)
				}
			}
			sort.Strings(rep.EnabledServers)
			sort.Strings(rep.DisabledServers)
		}
	}
	if errs := extMgr.LoadErrors(); len(errs) > 0 {
		rep.LoadErrors = errs
	}
	return rep
}

func (r *Runner) snapshotFrozenTools() []openAITool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]openAITool, len(r.frozenTools))
	copy(out, r.frozenTools)
	return out
}

// ensureSessionHeadForTurn initializes the frozen session head on turn 1 and,
// on subsequent turns, triggers an incremental MCP resync ONLY when:
//   - the user's prompt mentions MCP or a configured server name, OR
//   - a prior turn ran `tether mcp enable|disable|...` (pending completion), OR
//   - the user saved an explicit rule/decision/pattern to always use MCP.
// Normal turns keep frozenTools completely immutable for KV-cache reuse.
func (r *Runner) ensureSessionHeadForTurn(ctx context.Context, prompt string) (string, []openAITool) {
	r.mu.RLock()
	needInit := len(r.frozenTools) == 0
	r.mu.RUnlock()

	head, apiTools := r.ensureFrozenHead()
	asksMCP := r.shouldResyncMCPForPrompt(prompt)
	pending := r.consumeMCPResyncPending()
	if looksLikeChatMCPRule(prompt) {
		r.mu.Lock()
		r.alwaysUseMCP = true
		r.mu.Unlock()
	}
	r.mu.RLock()
	sessionRule := r.alwaysUseMCP
	r.mu.RUnlock()
	ruleAlwaysMCP := !asksMCP && !pending && (sessionRule || r.hasUserRuleAlwaysUseMCP())

	if needInit {
		// Turn 1 already ran SyncEnabledTools inside ensureFrozenHead.
		if asksMCP {
			rep := r.MCPStatusSnapshot()
			if notice := formatMCPStatusNotice(rep); notice != "" {
				r.QueueTailNotice(notice)
			}
		} else if r.extMCP != nil {
			if errs := r.extMCP.LoadErrors(); len(errs) > 0 {
				r.QueueTailNotice(formatMCPLoadErrorsNotice(errs))
			}
		}
		return head, apiTools
	}

	if !asksMCP && !pending && !ruleAlwaysMCP {
		return head, apiTools
	}

	rep, err := r.ResyncMCP(ctx)
	if err != nil {
		if asksMCP || pending {
			r.QueueTailNotice(fmt.Sprintf("MCP resync failed: %v", err))
		}
		return head, apiTools
	}
	if rep.Changed {
		apiTools = r.snapshotFrozenTools()
	}
	if asksMCP || rep.Changed || len(rep.LoadErrors) > 0 {
		if notice := formatMCPStatusNotice(rep); notice != "" {
			r.QueueTailNotice(notice)
		}
	}
	return head, apiTools
}

func (r *Runner) markMCPResyncPending() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.mcpResyncPending = true
	r.mu.Unlock()
}

func (r *Runner) consumeMCPResyncPending() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	pending := r.mcpResyncPending
	r.mcpResyncPending = false
	r.mu.Unlock()
	return pending
}

// commandMutatesTetherMCP detects `tether mcp enable|disable|add|remove|import|tools`
// executed via run_command so the next turn automatically finishes syncing what the
// user just asked to activate.
func commandMutatesTetherMCP(rawArgs string) bool {
	lower := strings.ToLower(rawArgs)
	if !strings.Contains(lower, "tether mcp") {
		return false
	}
	for _, sub := range []string{" enable", " disable", " add", " remove", " rm", " delete", " import", " tools"} {
		if strings.Contains(lower, "tether mcp"+sub) {
			return true
		}
	}
	return false
}

func isAlwaysUseMCPRuleText(text string) bool {
	low := strings.ToLower(text)
	hasMCP := containsWordFold(low, "mcp") || containsWordFold(low, "serena") || strings.Contains(low, "tree-sitter")
	if !hasMCP {
		return false
	}
	for _, kw := range []string{"always", "selalu", "wajib", "prefer", "utamakan", "prioritas", "rule:", "aturan:"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func looksLikeChatMCPRule(prompt string) bool {
	return isAlwaysUseMCPRuleText(prompt)
}

// hasUserRuleAlwaysUseMCP reports whether the user explicitly saved a pinned decision
// or learned pattern instructing Tether to always/prefer using MCP.
func (r *Runner) hasUserRuleAlwaysUseMCP() bool {
	if r == nil || r.engine == nil || r.depth != 0 || r.extMCP == nil {
		return false
	}
	matchesRule := func(text string) bool {
		return isAlwaysUseMCPRuleText(text)
	}
	if decisions, err := r.engine.InjectDecisions(20); err == nil {
		for _, d := range decisions {
			if matchesRule(d.Topic + " " + d.Decision + " " + d.Reason) {
				return true
			}
		}
	}
	if patterns, err := r.engine.InjectPatterns(20); err == nil {
		for _, p := range patterns {
			if matchesRule(p.Type + " " + p.Description) {
				return true
			}
		}
	}
	return false
}

// shouldResyncMCPForPrompt reports whether prompt explicitly asks about MCP or
// names a server currently registered in global/project mcp.json.
// Sub-agents (depth > 0) never trigger dynamic resyncs so crew KV-cache sharing
// and read-only scoping remain intact.
func (r *Runner) shouldResyncMCPForPrompt(prompt string) bool {
	if r == nil || strings.TrimSpace(prompt) == "" {
		return false
	}
	r.mu.RLock()
	extMgr := r.extMCP
	depth := r.depth
	r.mu.RUnlock()

	if depth != 0 || extMgr == nil {
		return false
	}
	lower := strings.ToLower(prompt)
	if containsWordFold(lower, "mcp") || strings.Contains(lower, "model context protocol") {
		return true
	}
	reg := extMgr.Registry()
	if reg == nil {
		return false
	}
	servers, err := reg.ListServers()
	if err != nil || len(servers) == 0 {
		return false
	}
	for _, s := range servers {
		name := strings.ToLower(strings.TrimSpace(s.Name))
		if len(name) < 3 {
			continue
		}
		if containsWordFold(lower, name) {
			return true
		}
	}
	return false
}

func containsWordFold(lowerText, lowerWord string) bool {
	if lowerWord == "" || lowerText == "" {
		return false
	}
	offset := 0
	for {
		idx := strings.Index(lowerText[offset:], lowerWord)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(lowerWord)

		prevOK := start == 0 || !isASCIIAlphaNum(lowerText[start-1])
		nextOK := end == len(lowerText) || !isASCIIAlphaNum(lowerText[end])
		if prevOK && nextOK {
			return true
		}
		offset = start + 1
	}
}

func isASCIIAlphaNum(b byte) bool {
	r := rune(b)
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func diffExternalTools(oldMap, newMap map[string]mcp.ExternalTool) (added, removed []string, changed bool) {
	for name, nt := range newMap {
		ot, ok := oldMap[name]
		if !ok {
			added = append(added, name)
			changed = true
		} else if !externalToolEqual(ot, nt) {
			changed = true
		}
	}
	for name := range oldMap {
		if _, ok := newMap[name]; !ok {
			removed = append(removed, name)
			changed = true
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed, changed
}

func externalToolEqual(a, b mcp.ExternalTool) bool {
	return a.Name == b.Name &&
		a.ServerName == b.ServerName &&
		a.OriginalName == b.OriginalName &&
		a.Description == b.Description &&
		a.ReadOnly == b.ReadOnly &&
		a.ReadOnlyHint == b.ReadOnlyHint &&
		bytes.Equal(a.InputSchema, b.InputSchema)
}

func sortedExternalToolNames(m map[string]mcp.ExternalTool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func formatMCPLoadErrorsNotice(errs map[string]string) string {
	if len(errs) == 0 {
		return ""
	}
	names := make([]string, 0, len(errs))
	for k := range errs {
		names = append(names, k)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, n := range names {
		parts = append(parts, fmt.Sprintf("%s (%s)", n, errs[n]))
	}
	return "MCP server connection issue: " + strings.Join(parts, "; ") + ". Run `tether mcp test <name>` or `/mcp resync` to retry."
}

func formatMCPStatusNotice(rep MCPResyncReport) string {
	var parts []string
	if rep.Changed {
		var delta []string
		if len(rep.ConnectedNew) > 0 {
			delta = append(delta, "connected "+strings.Join(rep.ConnectedNew, ", "))
		}
		if len(rep.Disconnected) > 0 {
			delta = append(delta, "disconnected "+strings.Join(rep.Disconnected, ", "))
		}
		if len(rep.AddedTools) > 0 {
			delta = append(delta, fmt.Sprintf("added %d tool(s): %s", len(rep.AddedTools), strings.Join(rep.AddedTools, ", ")))
		}
		if len(rep.RemovedTools) > 0 {
			delta = append(delta, fmt.Sprintf("removed %d tool(s)", len(rep.RemovedTools)))
		}
		if len(delta) > 0 {
			parts = append(parts, "MCP resynced: "+strings.Join(delta, "; "))
		}
	}

	switch {
	case rep.ConfiguredCount == 0:
		parts = append(parts, "MCP status: no external MCP servers configured in ~/.config/tether/mcp.json or .tether/mcp.json. Tether supports external MCP servers via `tether mcp import --source agy|claude|cursor`, `tether mcp add <name> ...`, or Web UI (/mcp); once enabled, asking about MCP or running `/mcp resync` loads them into this session without restarting.")
	case len(rep.EnabledServers) == 0:
		parts = append(parts, fmt.Sprintf("MCP status: no external MCP servers enabled (disabled drafts: %s). Run `tether mcp test <name> && tether mcp enable <name>` or enable in Web UI (/mcp), then ask again or run `/mcp resync`.", strings.Join(rep.DisabledServers, ", ")))
	default:
		if len(rep.ActiveTools) > 0 {
			parts = append(parts, fmt.Sprintf("MCP status: enabled servers [%s]; active session tools (%d): %s.", strings.Join(rep.EnabledServers, ", "), len(rep.ActiveTools), strings.Join(rep.ActiveTools, ", ")))
		} else {
			parts = append(parts, fmt.Sprintf("MCP status: enabled servers [%s], but 0 tools are currently active in this session.", strings.Join(rep.EnabledServers, ", ")))
		}
		if len(rep.DisabledServers) > 0 {
			parts = append(parts, fmt.Sprintf("Disabled drafts: %s.", strings.Join(rep.DisabledServers, ", ")))
		}
	}

	if len(rep.LoadErrors) > 0 {
		parts = append(parts, formatMCPLoadErrorsNotice(rep.LoadErrors))
	}
	return strings.Join(parts, " ")
}
