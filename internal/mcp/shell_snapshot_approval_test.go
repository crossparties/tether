package mcp

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crossparties/tether/internal/core"
	"github.com/crossparties/tether/internal/snapshot"
)

func runGitForTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, string(out))
	}
	return string(out)
}

func TestRunCommandSnapshotUndo_RmMoveSedAndCreate(t *testing.T) {
	s, ws := newApprovalTestServer(t)
	store := snapshot.New(ws)
	s.SetSnapshotContext(store, "turn-shell-1", "")
	withAsker(t, s, VerdictOnce, nil)

	// Seed files in workspace.
	if err := os.MkdirAll(filepath.Join(ws, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "pkg", "a.txt"), []byte("alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "pkg", "b.txt"), []byte("beta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "old.txt"), []byte("old-name\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "edit.txt"), []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Execute mutating shell commands: rm -rf, mv, in-place rewrite, and create.
	cmds := []string{
		"rm -rf pkg",
		"mv old.txt moved.txt",
		"sed -i 's/world/tether/' edit.txt",
		"printf 'created\\n' > created.txt",
	}
	for _, cmd := range cmds {
		// First call triggers asker (records one-shot grant), second call executes.
		_ = callCommand(t, s, cmd)
		out := callCommand(t, s, cmd)
		if strings.Contains(out, "APPROVAL REQUIRED") || strings.Contains(out, "exit error") {
			t.Fatalf("command %q failed: %s", cmd, out)
		}
	}

	// Confirm mutations took place on disk.
	if _, err := os.Stat(filepath.Join(ws, "pkg")); !os.IsNotExist(err) {
		t.Fatalf("expected pkg/ to be deleted before undo")
	}
	if _, err := os.Stat(filepath.Join(ws, "moved.txt")); err != nil {
		t.Fatalf("expected moved.txt to exist before undo: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, "created.txt")); err != nil {
		t.Fatalf("expected created.txt to exist before undo: %v", err)
	}

	// Undo the turn and assert everything is restored to pre-command state.
	restored, err := store.Restore("turn-shell-1", ws)
	if err != nil {
		t.Fatalf("Restore: %v (restored=%v)", err, restored)
	}

	gotA, err := os.ReadFile(filepath.Join(ws, "pkg", "a.txt"))
	if err != nil || string(gotA) != "alpha\n" {
		t.Fatalf("pkg/a.txt after undo = %q, err=%v", gotA, err)
	}
	gotB, err := os.ReadFile(filepath.Join(ws, "pkg", "b.txt"))
	if err != nil || string(gotB) != "beta\n" {
		t.Fatalf("pkg/b.txt after undo = %q, err=%v", gotB, err)
	}
	gotOld, err := os.ReadFile(filepath.Join(ws, "old.txt"))
	if err != nil || string(gotOld) != "old-name\n" {
		t.Fatalf("old.txt after undo = %q, err=%v", gotOld, err)
	}
	if _, err := os.Stat(filepath.Join(ws, "moved.txt")); !os.IsNotExist(err) {
		t.Fatalf("moved.txt should be removed after undo")
	}
	gotEdit, err := os.ReadFile(filepath.Join(ws, "edit.txt"))
	if err != nil || string(gotEdit) != "hello world\n" {
		t.Fatalf("edit.txt after undo = %q, err=%v", gotEdit, err)
	}
	if _, err := os.Stat(filepath.Join(ws, "created.txt")); !os.IsNotExist(err) {
		t.Fatalf("created.txt should be removed after undo")
	}
}

func TestRunCommandSnapshotUndo_GitCheckoutAndResetHard(t *testing.T) {
	s, ws := newApprovalTestServer(t)
	store := snapshot.New(ws)
	withAsker(t, s, VerdictOnce, nil)

	runGitForTest(t, ws, "init")
	runGitForTest(t, ws, "config", "user.name", "Test User")
	runGitForTest(t, ws, "config", "user.email", "test@example.com")

	mainFile := filepath.Join(ws, "main.go")
	if err := os.WriteFile(mainFile, []byte("package main\n// committed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitForTest(t, ws, "add", "main.go")
	runGitForTest(t, ws, "commit", "-m", "init")

	// Simulate valuable uncommitted edits and an untracked file.
	uncommitted := "package main\n// uncommitted work worth keeping\n"
	if err := os.WriteFile(mainFile, []byte(uncommitted), 0o644); err != nil {
		t.Fatal(err)
	}
	notesFile := filepath.Join(ws, "notes.txt")
	if err := os.WriteFile(notesFile, []byte("scratch notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Turn 1: agent accidentally discards uncommitted changes via git checkout -- main.go.
	s.SetSnapshotContext(store, "turn-git-checkout", "")
	_ = callCommand(t, s, "git checkout -- main.go")
	if out := callCommand(t, s, "git checkout -- main.go"); strings.Contains(out, "exit error") || strings.Contains(out, "APPROVAL REQUIRED") {
		t.Fatalf("git checkout failed: %s", out)
	}
	if got, _ := os.ReadFile(mainFile); string(got) != "package main\n// committed\n" {
		t.Fatalf("expected git checkout to revert main.go, got %q", got)
	}
	if _, err := store.Restore("turn-git-checkout", ws); err != nil {
		t.Fatalf("Restore turn-git-checkout: %v", err)
	}
	if got, _ := os.ReadFile(mainFile); string(got) != uncommitted {
		t.Fatalf("after undo main.go = %q, want %q", got, uncommitted)
	}

	// Turn 2: agent runs git reset --hard && git clean -fd wiping uncommitted + untracked.
	s.SetSnapshotContext(store, "turn-git-reset", "")
	cmd := "git reset --hard && git clean -fd"
	_ = callCommand(t, s, cmd)
	if out := callCommand(t, s, cmd); strings.Contains(out, "exit error") || strings.Contains(out, "APPROVAL REQUIRED") {
		t.Fatalf("git reset && clean failed: %s", out)
	}
	if _, err := os.Stat(notesFile); !os.IsNotExist(err) {
		t.Fatalf("expected notes.txt to be removed by git clean -fd")
	}
	if _, err := store.Restore("turn-git-reset", ws); err != nil {
		t.Fatalf("Restore turn-git-reset: %v", err)
	}
	if got, _ := os.ReadFile(mainFile); string(got) != uncommitted {
		t.Fatalf("after reset undo main.go = %q, want %q", got, uncommitted)
	}
	if got, err := os.ReadFile(notesFile); err != nil || string(got) != "scratch notes\n" {
		t.Fatalf("after reset undo notes.txt = %q, err=%v", got, err)
	}
}

func TestDestructiveCommandsAlwaysAsk(t *testing.T) {
	s, ws := newApprovalTestServer(t)
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "b.txt"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Even if a prefix grant for "rm" was manually planted in DB, destructive
	// commands must ignore prefix grants and ask.
	if err := s.engine.AddCommandGrant("rm", true); err != nil {
		t.Fatal(err)
	}
	asked := 0
	withAsker(t, s, VerdictFolder, &asked)

	_ = callCommand(t, s, "rm -f a.txt")
	if asked != 1 {
		t.Fatalf("destructive rm must bypass prefix grant and ask once, asked=%d", asked)
	}
	// Execute the once-approved command.
	if out := callCommand(t, s, "rm -f a.txt"); strings.Contains(out, "Approved") || strings.Contains(out, "APPROVAL REQUIRED") {
		t.Fatalf("approved destructive command should execute once, got: %s", out)
	}
	// A different target or repeat with VerdictFolder must ask again (never stored prefix).
	_ = callCommand(t, s, "rm -f b.txt")
	if asked != 2 {
		t.Fatalf("second destructive command after VerdictFolder must ask again, asked=%d", asked)
	}

	// 2. VerdictSession ("approve all") must NOT silence subsequent destructive commands.
	if err := os.WriteFile(filepath.Join(ws, "c.txt"), []byte("c"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "d.txt"), []byte("d"), 0o644); err != nil {
		t.Fatal(err)
	}
	askedSession := 0
	withAsker(t, s, VerdictSession, &askedSession)

	_ = callWrite(t, s, "safe.go", "package safe\n")
	if askedSession != 1 {
		t.Fatalf("initial write asks once for VerdictSession, asked=%d", askedSession)
	}
	// Non-destructive write succeeds silently under session blanket approval.
	if out := callWrite(t, s, "safe2.go", "package safe\n"); strings.Contains(out, "Approved") {
		t.Fatalf("non-destructive write should be silent after VerdictSession, got: %s", out)
	}
	// Destructive commands MUST still prompt even though approveAll is true.
	for i, cmd := range []string{"rm -f c.txt", "rm -f d.txt", "git reset --hard", "git checkout -- .", "git clean -fd", "find . -name '*.tmp' -delete"} {
		out := callCommand(t, s, cmd)
		wantAsked := 1 + i + 1
		if askedSession != wantAsked {
			t.Fatalf("destructive command %q must still ask even under VerdictSession (asked=%d want=%d, out=%s)", cmd, askedSession, wantAsked, out)
		}
		// Verify Decision.ForceAsk is set by checking the preflight/gate path works.
		args, _ := json.Marshal(map[string]string{"command": cmd})
		mut, _, _ := s.prepareMutation("run_command", args)
		if mut != nil && !s.mutationDecision(mut).ForceAsk {
			t.Fatalf("expected ForceAsk=true for %q", cmd)
		}
	}

	// 3. toolApproveChange with kind="command-prefix" on a destructive command downgrades to exact one-shot.
	if err := os.WriteFile(filepath.Join(ws, "e.txt"), []byte("e"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.SetAskPolicy(nil)
	s.approveAll = false
	args, _ := json.Marshal(map[string]string{"path": "rm -f e.txt", "kind": core.GrantKindCommandPrefix})
	res, _ := s.CallTool("approve_change", args)
	if !strings.Contains(res, "once") {
		t.Fatalf("expected destructive prefix approve_change to downgrade to once, got: %s", res)
	}
	if out := callCommand(t, s, "rm -f e.txt"); strings.Contains(out, "APPROVAL REQUIRED") {
		t.Fatalf("exact downgraded grant should allow rm -f e.txt once, got: %s", out)
	}
	if out := callCommand(t, s, "rm -f e.txt"); !strings.Contains(out, "APPROVAL REQUIRED") {
		t.Fatalf("second run after downgraded grant must ask again, got: %s", out)
	}
}

func TestPlanAndReviewModeBlockMutatingShellInMCP(t *testing.T) {
	s, _ := newApprovalTestServer(t)
	s.SetAutoApprovePolicy(func(d Decision) bool { return true })

	for _, mode := range []string{"plan", "review"} {
		if err := s.engine.SetMode(mode); err != nil {
			t.Fatal(err)
		}
		for _, safe := range []string{"git status", "ls -la"} {
			if out := callCommand(t, s, safe); strings.Contains(out, "Tether Guard") || strings.Contains(out, "blocked in") {
				t.Fatalf("mode %s should allow read-only %q, got: %s", mode, safe, out)
			}
		}
		for _, mut := range []string{"rm\ta.go", "sed --in-place 's/a/b/' a.go", "git commit -m x"} {
			out := callCommand(t, s, mut)
			if !strings.Contains(out, "Tether Guard") && !strings.Contains(out, "blocked in") {
				t.Fatalf("mode %s must block mutating shell %q, got: %s", mode, mut, out)
			}
		}
	}
}
