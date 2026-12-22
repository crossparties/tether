package harness

import (
	"testing"

	"github.com/crossparties/tether/internal/core"
	"github.com/crossparties/tether/internal/mcp"
)

func TestToolPolicyCoversEveryMCPCoreToolAndExternalReadOnly(t *testing.T) {
	eng, err := core.NewEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	r := NewRunner(eng, Config{})
	defer r.Close()

	// Every core tool exposed by mcp.Server must have an entry in coreToolPolicies.
	for _, tool := range r.mcp.ListTools() {
		if !isAllowedCoreRunnerTool(tool.Name) {
			t.Errorf("core MCP tool %q missing from coreToolPolicies", tool.Name)
		}
	}

	// Verify read-only MCP external tools classify as read-only (parallelizable & non-mutating).
	r.mu.Lock()
	r.frozenTools = []openAITool{{Type: "function"}}
	r.frozenExtTools = map[string]mcp.ExternalTool{
		"mcp_serena__find_symbol": {Name: "mcp_serena__find_symbol", ReadOnly: true},
		"mcp_custom__delete_item": {Name: "mcp_custom__delete_item", ReadOnly: false},
	}
	r.mu.Unlock()

	roCall := toolCall{Function: functionCall{Name: "mcp_serena__find_symbol", Arguments: `{}`}}
	mutCall := toolCall{Function: functionCall{Name: "mcp_custom__delete_item", Arguments: `{}`}}
	if !r.isReadOnlyCall(roCall) || r.isMutatingRunnerToolForRunner(roCall.Function.Name, nil) {
		t.Fatalf("expected read-only external MCP tool to be classified read-only")
	}
	if r.isReadOnlyCall(mutCall) || !r.isMutatingRunnerToolForRunner(mutCall.Function.Name, nil) {
		t.Fatalf("expected non-read-only external MCP tool to be classified mutating")
	}

	roCmd := toolCall{Function: functionCall{Name: "run_command", Arguments: `{"command":"git status"}`}}
	mutCmd := toolCall{Function: functionCall{Name: "run_command", Arguments: `{"command":"rm -rf tmp"}`}}
	if r.isBatchPreflightCandidate(roCmd) {
		t.Fatalf("read-only run_command must not trigger batch preflight")
	}
	if !r.isBatchPreflightCandidate(mutCmd) {
		t.Fatalf("mutating run_command must trigger batch preflight")
	}
}
