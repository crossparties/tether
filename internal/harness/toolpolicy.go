package harness

import (
	"encoding/json"
	"strings"

	"github.com/crossparties/tether/internal/safety"
)

// toolPolicy is the single source of truth for how the harness treats a core tool.
// Every "is this tool read-only / allowed here" question must go through this table
// (or the Runner helpers below) instead of re-listing tool names at the call site.
type toolPolicy struct {
	CoreRunner   bool // exposed to the main runner loop
	ReadOnly     bool // statically read-only: parallelizable, deduplicable, allowed in /btw and read-only crews
	Mutating     bool // statically mutating (run_command and todo_manage are classified per call)
	CrewDiffProv bool // included in Mode 2 (different-provider crew) focused core toolset
}

var coreToolPolicies = map[string]toolPolicy{
	"read_file":    {CoreRunner: true, ReadOnly: true, CrewDiffProv: true},
	"glob":         {CoreRunner: true, ReadOnly: true, CrewDiffProv: true},
	"grep":         {CoreRunner: true, ReadOnly: true, CrewDiffProv: true},
	"kb_search":    {CoreRunner: true, ReadOnly: true, CrewDiffProv: true},
	"code_lookup":  {CoreRunner: true, ReadOnly: true, CrewDiffProv: true},
	"file_outline": {CoreRunner: true, ReadOnly: true, CrewDiffProv: true},
	"write_file":   {CoreRunner: true, Mutating: true, CrewDiffProv: true},
	"edit_file":    {CoreRunner: true, Mutating: true, CrewDiffProv: true},
	"mode_set":     {CoreRunner: true, Mutating: true},
	"decision_add": {CoreRunner: true, Mutating: true, CrewDiffProv: true},
	"run_command":  {CoreRunner: true, CrewDiffProv: true},
	"todo_manage":  {CoreRunner: true},
}

func isStaticReadOnlyTool(name string) bool { return coreToolPolicies[name].ReadOnly }

func isDiffProvCrewTool(name string) bool { return coreToolPolicies[name].CrewDiffProv }

func isAllowedCoreRunnerTool(name string) bool { return coreToolPolicies[name].CoreRunner }

// isBtwAllowedTool: /btw side-chat may only use statically read-only core tools.
func isBtwAllowedTool(name string) bool { return isStaticReadOnlyTool(name) }

func isTodoListAction(action string) bool {
	return strings.EqualFold(strings.TrimSpace(action), "list")
}

// isReadOnlyToolCall covers core tools only (static read-only plus `todo_manage list`).
func isReadOnlyToolCall(tc toolCall) bool {
	if isStaticReadOnlyTool(tc.Function.Name) {
		return true
	}
	if tc.Function.Name != "todo_manage" {
		return false
	}
	var p struct {
		Action string `json:"action"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(tc.Function.Arguments)), &p); err != nil {
		return false
	}
	return isTodoListAction(p.Action)
}

// isReadOnlyCall is isReadOnlyToolCall plus enabled read-only external MCP tools.
func (r *Runner) isReadOnlyCall(tc toolCall) bool {
	return isReadOnlyToolCall(tc) || r.isReadOnlyExternalTool(tc.Function.Name)
}

func (r *Runner) isReadOnlyExternalTool(name string) bool {
	if !strings.HasPrefix(name, "mcp_") {
		return false
	}
	extTool, _, ok := r.resolveFrozenExternalTool(name)
	return ok && extTool.ReadOnly
}

// isBatchPreflightCandidate reports whether a call needs an approval gate that can be
// fired in parallel with its neighbours.
func (r *Runner) isBatchPreflightCandidate(tc toolCall) bool {
	switch tc.Function.Name {
	case "write_file", "edit_file":
		return true
	case "run_command":
		var p struct {
			Command string `json:"command"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(tc.Function.Arguments)), &p) == nil {
			ok, _ := safety.IsReadOnlyCommand(p.Command)
			return !ok
		}
		return true
	}
	return false
}

func (r *Runner) isMutatingRunnerToolForRunner(name string, args map[string]any) bool {
	if strings.HasPrefix(name, "mcp_") {
		return !r.isReadOnlyExternalTool(name)
	}
	return isMutatingRunnerTool(name, args)
}

func isMutatingRunnerTool(name string, args map[string]any) bool {
	if coreToolPolicies[name].Mutating {
		return true
	}
	switch name {
	case "todo_manage":
		action, _ := args["action"].(string)
		return !isTodoListAction(action)
	case "run_command":
		cmd, _ := args["command"].(string)
		ok, _ := safety.IsReadOnlyCommand(cmd)
		return !ok
	}
	return false
}
