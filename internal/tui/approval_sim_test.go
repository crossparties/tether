package tui

import (
	"fmt"
	"testing"

	"github.com/crossparties/tether/internal/ui"
	"github.com/crossparties/tether/internal/tui/views"
)

// TestSimulateApprovalQueue is a narrative walkthrough of the approval queue.
// Run with: go test ./internal/tui/ -run TestSimulateApprovalQueue -v
func TestSimulateApprovalQueue(t *testing.T) {
	ui.SetEnabled(false)
	defer ui.ClearOverride()

	m := NewModel(".")
	m = m.Update(WindowSizeMsg{Width: 100, Height: 30})

	replyA := make(chan int, 1)
	replyB := make(chan int, 1)
	replyC := make(chan int, 1)

	// --- Step 1: three agents request approval concurrently -----------------
	m = m.Update(ApprovalGateMsg{
		Request: ApprovalRequest{AgentName: "Main Agent", ActionType: "run_command", Target: "rm -rf dist/"},
		ReplyCh: replyA,
	})
	m = m.Update(ApprovalGateMsg{
		Request: ApprovalRequest{AgentName: "Crew [api]", ActionType: "write_file", Target: "internal/api/handler.go"},
		ReplyCh: replyB,
	})
	m = m.Update(ApprovalGateMsg{
		Request: ApprovalRequest{AgentName: "Crew [db]", ActionType: "run_command", Target: "psql -c 'DROP TABLE users'"},
		ReplyCh: replyC,
	})

	fmt.Printf("\n=== STEP 1: 3 approvals queued (active=%q, queued=%d) ===\n%s\n",
		m.Approval.Target, len(m.approvalQueue), m.View())

	// --- Step 2: cycle forward with ']' -------------------------------------
	m = m.Update(KeyMsg{Type: KeyRune, Rune: ']'})
	fmt.Printf("\n=== STEP 2: pressed ']' -> active=%q ===\n%s\n", m.Approval.Target, m.View())

	// --- Step 3: cycle backward with '[' ------------------------------------
	m = m.Update(KeyMsg{Type: KeyRune, Rune: '['})
	fmt.Printf("\n=== STEP 3: pressed '[' -> active=%q ===\n%s\n", m.Approval.Target, m.View())

	// --- Step 4: approve the active one with 'y' ----------------------------
	active := m.Approval.Target
	m = m.Update(KeyMsg{Type: KeyRune, Rune: 'y'})
	fmt.Printf("\n=== STEP 4: pressed 'y' on %q -> next active=%q, queued=%d ===\n%s\n",
		active, m.Approval.Target, len(m.approvalQueue), m.View())

	// --- Step 5: approve everything remaining with '0' ----------------------
	m = m.Update(KeyMsg{Type: KeyRune, Rune: '0'})
	fmt.Printf("\n=== STEP 5: pressed '0' (approve all) -> active=%v queued=%d ===\n",
		m.Approval, len(m.approvalQueue))

	// --- Verdicts delivered to every waiting worker -------------------------
	for name, ch := range map[string]chan int{"A": replyA, "B": replyB, "C": replyC} {
		select {
		case v := <-ch:
			fmt.Printf("  reply%s = %s\n", name, views.ApprovalOptionLabels[views.ApprovalOptionIndex(v)])
		default:
			t.Fatalf("reply%s was never unblocked", name)
		}
	}
}
