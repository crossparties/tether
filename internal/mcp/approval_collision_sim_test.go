package mcp

// This file is a narrative walkthrough of grant collisions: what happens when a
// second approval request arrives for a target that an earlier verdict already
// (partly) covers. It is a simulation, not a unit test -- it prints the state
// after every step so a reader can see which grant fired and which did not.
//
// Run with:
//   go test ./internal/mcp/ -run TestSimulateGrantCollisions -v

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// simAsker answers with a scripted verdict per call and records what it was
// asked, so the simulation can show "the user was prompted" vs "the grant
// answered silently".
type simAsker struct {
	verdicts []Verdict
	asked    []Decision
}

func (a *simAsker) policy() func(Decision) (Verdict, bool) {
	return func(d Decision) (Verdict, bool) {
		a.asked = append(a.asked, d)
		if len(a.verdicts) == 0 {
			return VerdictReject, true
		}
		v := a.verdicts[0]
		a.verdicts = a.verdicts[1:]
		return v, true
	}
}

func simWrite(t *testing.T, s *Server, path, content string) string {
	t.Helper()
	args, _ := json.Marshal(map[string]string{"path": path, "content": content})
	out, _ := s.CallTool("write_file", args)
	return out
}

func simRun(t *testing.T, s *Server, cmd string) string {
	t.Helper()
	args, _ := json.Marshal(map[string]string{"command": cmd})
	out, _ := s.CallTool("run_command", args)
	return out
}

// simGrants prints the live grant table so the reader can see what was stored.
func simGrants(t *testing.T, s *Server) string {
	t.Helper()
	grants, err := s.engine.ListApprovalGrants()
	if err != nil {
		t.Fatalf("ListApprovalGrants: %v", err)
	}
	if len(grants) == 0 {
		return "    (no grants)"
	}
	var b strings.Builder
	for _, g := range grants {
		fmt.Fprintf(&b, "    kind=%-14s scope=%q\n", g.Kind, g.PathScope)
	}
	return strings.TrimRight(b.String(), "\n")
}

func simStep(t *testing.T, n int, title string, s *Server, out string, a *simAsker) {
	t.Helper()
	prompted := "no (grant answered)"
	if len(a.asked) > 0 {
		prompted = fmt.Sprintf("YES -> %q", a.asked[len(a.asked)-1].Label)
		a.asked = nil
	}
	verdict := strings.SplitN(strings.TrimSpace(out), "\n", 2)[0]
	if len(verdict) > 100 {
		verdict = verdict[:100] + "…"
	}
	fmt.Printf("\n=== STEP %d: %s ===\n", n, title)
	fmt.Printf("  prompted : %s\n", prompted)
	fmt.Printf("  result   : %s\n", verdict)
	fmt.Printf("  grants   :\n%s\n", simGrants(t, s))
}

// TestSimulateGrantCollisions walks the four collision shapes that matter:
// folder-then-sibling, folder-then-outside, command-prefix-then-variant, and
// path-grant-vs-command-grant isolation.
func TestSimulateGrantCollisions(t *testing.T) {
	s, _ := newApprovalTestServer(t)
	a := &simAsker{}
	s.SetAskPolicy(a.policy())

	// ---------------------------------------------------------------- case 1
	// "Approve this folder" on internal/api, then a write to a sibling file in
	// the same folder. The second request must NOT prompt.
	a.verdicts = []Verdict{VerdictFolder}
	out := simWrite(t, s, "internal/api/handler.go", "package api\n")
	simStep(t, 1, "write internal/api/handler.go -> Approve this folder", s, out, a)

	out = simWrite(t, s, "internal/api/router.go", "package api\n")
	simStep(t, 2, "write internal/api/router.go (same folder, no prompt expected)", s, out, a)

	// ---------------------------------------------------------------- case 2
	// A sibling directory that shares a string prefix but not a path segment.
	// "internal/api" must not cover "internal/api-v2".
	out = simWrite(t, s, "internal/api-v2/client.go", "package apiv2\n")
	simStep(t, 3, "write internal/api-v2/client.go (prefix trap: must PROMPT)", s, out, a)

	// ---------------------------------------------------------------- case 3
	// Command prefix collision: approve "go test" as a folder-style prefix, then
	// run a variant. "go test ./..." must be covered; "go testall" must not.
	a.verdicts = []Verdict{VerdictFolder}
	out = simRun(t, s, "go test ./internal/core")
	simStep(t, 4, "run 'go test ./internal/core' -> Approve this folder (prefix grant)", s, out, a)

	out = simRun(t, s, "go test ./internal/mcp")
	simStep(t, 5, "run 'go test ./internal/mcp' (same prefix, no prompt expected)", s, out, a)

	out = simRun(t, s, "go testall")
	simStep(t, 6, "run 'go testall' (token-boundary trap: must PROMPT)", s, out, a)

	// ---------------------------------------------------------------- case 4
	// Cross-kind isolation: the path grant for internal/api must not authorize a
	// shell command that happens to mention that directory.
	out = simRun(t, s, "rm -rf internal/api")
	simStep(t, 7, "run 'rm -rf internal/api' (path grant must NOT cover commands)", s, out, a)

	// ---------------------------------------------------------------- case 5
	// Exact command grant is consumed on use: "approve once" really means once.
	a.verdicts = []Verdict{VerdictOnce}
	out = simRun(t, s, "make build")
	simStep(t, 8, "run 'make build' -> Approve once", s, out, a)

	out = simRun(t, s, "make build")
	simStep(t, 9, "run 'make build' again (one-shot grant consumed: must PROMPT)", s, out, a)

	// ---------------------------------------------------------------- case 6
	// Workspace-root grant: "." covers everything, including paths that were
	// never named in any earlier request.
	a.verdicts = []Verdict{VerdictFolder}
	out = simWrite(t, s, "cmd/tether/main.go", "package main\n")
	simStep(t, 10, "write cmd/tether/main.go -> Approve this folder (root)", s, out, a)

	out = simWrite(t, s, "docs/anything/deep.md", "hello\n")
	simStep(t, 11, "write docs/anything/deep.md (root grant covers all: no prompt)", s, out, a)

	fmt.Printf("\n=== FINAL GRANT TABLE ===\n%s\n", simGrants(t, s))
}
