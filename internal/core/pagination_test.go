package core

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/crossparties/tether/internal/pagination"
)

func TestListThreadEventsPageBackwardCursorTraversal(t *testing.T) {
	ws := t.TempDir()
	eng, err := NewEngine(ws)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	th, err := eng.CreateThread("th-cursor", "Cursor Thread", "code")
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	for i := 1; i <= 11; i++ {
		if _, err := eng.AppendThreadEvent(ConversationEvent{
			ThreadID:    th.ID,
			Role:        "user",
			PayloadJSON: fmt.Sprintf(`{"content":"msg-%d"}`, i),
		}); err != nil {
			t.Fatalf("AppendThreadEvent %d: %v", i, err)
		}
	}
	// Also append crew events to verify actor isolation
	if _, err := eng.AppendThreadEvent(ConversationEvent{
		ThreadID:    th.ID,
		CrewID:      "crew-1",
		Role:        "user",
		PayloadJSON: `{"content":"crew-only"}`,
	}); err != nil {
		t.Fatalf("AppendThreadEvent crew: %v", err)
	}

	// Page 1: newest 4 main events -> seq 8, 9, 10, 11
	p1, err := eng.ListThreadEventsPage(th.ID, "", pagination.CursorRequest{Limit: 4})
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if p1.Meta.Total != 11 || !p1.Meta.HasMore || p1.Meta.NextBeforeSeq != 8 {
		t.Fatalf("p1 meta = %+v, want Total=11 HasMore=true NextBeforeSeq=8", p1.Meta)
	}
	if len(p1.Items) != 4 || p1.Items[0].Seq != 8 || p1.Items[3].Seq != 11 {
		t.Fatalf("p1 seqs = [%d..%d] len=%d", p1.Items[0].Seq, p1.Items[len(p1.Items)-1].Seq, len(p1.Items))
	}

	// Page 2: before_seq=8 -> seq 4, 5, 6, 7
	p2, err := eng.ListThreadEventsPage(th.ID, "", pagination.CursorRequest{Limit: 4, BeforeSeq: p1.Meta.NextBeforeSeq})
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	if !p2.Meta.HasMore || p2.Meta.NextBeforeSeq != 4 || len(p2.Items) != 4 || p2.Items[0].Seq != 4 || p2.Items[3].Seq != 7 {
		t.Fatalf("p2 = %+v", p2.Meta)
	}

	// Page 3: before_seq=4 -> seq 1, 2, 3 (no more)
	p3, err := eng.ListThreadEventsPage(th.ID, "", pagination.CursorRequest{Limit: 4, BeforeSeq: p2.Meta.NextBeforeSeq})
	if err != nil {
		t.Fatalf("page 3: %v", err)
	}
	if p3.Meta.HasMore || p3.Meta.NextBeforeSeq != 0 || len(p3.Items) != 3 || p3.Items[0].Seq != 1 || p3.Items[2].Seq != 3 {
		t.Fatalf("p3 = %+v len=%d", p3.Meta, len(p3.Items))
	}
}

func TestOffsetPaginatedQueries(t *testing.T) {
	ws := t.TempDir()
	eng, err := NewEngine(ws)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	// Threads
	for i := 0; i < 5; i++ {
		if _, err := eng.CreateThread(fmt.Sprintf("t-%d", i), fmt.Sprintf("Thread %d", i), "code"); err != nil {
			t.Fatalf("CreateThread: %v", err)
		}
	}
	tp, err := eng.ListThreadsPage(pagination.OffsetRequest{Limit: 2, Offset: 0})
	if err != nil || len(tp.Items) != 2 || tp.Meta.Total < 5 || !tp.Meta.HasMore {
		t.Fatalf("ListThreadsPage = items:%d meta:%+v err:%v", len(tp.Items), tp.Meta, err)
	}

	// Decisions & Patterns
	for i := 0; i < 4; i++ {
		if err := eng.AddDecision("topic", fmt.Sprintf("dec-%d", i), "why"); err != nil {
			t.Fatalf("AddDecision: %v", err)
		}
		if err := eng.AddPattern("style", fmt.Sprintf("pat-%d", i)); err != nil {
			t.Fatalf("AddPattern: %v", err)
		}
	}
	dp, err := eng.ListDecisionsPage(pagination.OffsetRequest{Limit: 2, Offset: 2})
	if err != nil || len(dp.Items) != 2 || dp.Meta.Total != 4 || dp.Meta.HasMore {
		t.Fatalf("ListDecisionsPage = items:%d meta:%+v err:%v", len(dp.Items), dp.Meta, err)
	}
	pp, err := eng.ListPatternsPage(pagination.OffsetRequest{Limit: 3, Offset: 0})
	if err != nil || len(pp.Items) != 3 || pp.Meta.Total != 4 || !pp.Meta.HasMore {
		t.Fatalf("ListPatternsPage = items:%d meta:%+v err:%v", len(pp.Items), pp.Meta, err)
	}

	// Todos with exact pending/completed totals
	for i := 0; i < 5; i++ {
		id, err := eng.AddTodo(fmt.Sprintf("todo-%d", i), "")
		if err != nil {
			t.Fatalf("AddTodo: %v", err)
		}
		if i < 2 {
			if err := eng.CompleteTodo(int(id)); err != nil {
				t.Fatalf("CompleteTodo: %v", err)
			}
		}
	}
	todoPage, pendingTotal, completedTotal, err := eng.ListTodosPage(true, pagination.OffsetRequest{Limit: 2, Offset: 0})
	if err != nil {
		t.Fatalf("ListTodosPage: %v", err)
	}
	if len(todoPage.Items) != 2 || todoPage.Meta.Total != 5 || !todoPage.Meta.HasMore || pendingTotal != 3 || completedTotal != 2 {
		t.Fatalf("ListTodosPage = items:%d meta:%+v pending:%d completed:%d", len(todoPage.Items), todoPage.Meta, pendingTotal, completedTotal)
	}

	// Crews
	for i := 0; i < 3; i++ {
		if err := eng.CreateCrewSession(CrewSession{
			ID:             fmt.Sprintf("crew-%d", i),
			ParentThreadID: eng.SessionID,
			Name:           fmt.Sprintf("Worker %d", i),
		}); err != nil {
			t.Fatalf("CreateCrewSession: %v", err)
		}
	}
	cp, err := eng.ListCrewSessionsPage(eng.SessionID, pagination.OffsetRequest{Limit: 2, Offset: 0})
	if err != nil || len(cp.Items) != 2 || cp.Meta.Total != 3 || !cp.Meta.HasMore {
		t.Fatalf("ListCrewSessionsPage = items:%d meta:%+v err:%v", len(cp.Items), cp.Meta, err)
	}

	// Grants
	for i := 0; i < 3; i++ {
		if err := eng.AddApprovalGrant(fmt.Sprintf("dir-%d", i), "path"); err != nil {
			t.Fatalf("AddApprovalGrant: %v", err)
		}
	}
	gp, err := eng.ListApprovalGrantsPage(pagination.OffsetRequest{Limit: 2, Offset: 0})
	if err != nil || len(gp.Items) != 2 || gp.Meta.Total != 3 || !gp.Meta.HasMore {
		t.Fatalf("ListApprovalGrantsPage = items:%d meta:%+v err:%v", len(gp.Items), gp.Meta, err)
	}
}

func TestMigrateForwardCompatAndCacheFastPath(t *testing.T) {
	ws := t.TempDir()
	eng, err := NewEngine(ws)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	// Verify cache.db user_version is stamped and pagination indexes exist
	var cacheVer int
	if err := eng.CacheDB().QueryRow("PRAGMA user_version;").Scan(&cacheVer); err != nil || cacheVer != CacheSchemaVersion {
		t.Fatalf("cache.db user_version = %d (err=%v), want %d", cacheVer, err, CacheSchemaVersion)
	}
	for _, idx := range []string{
		"idx_conversation_events_thread_crew_seq",
		"idx_conversation_threads_updated",
		"idx_crew_sessions_parent_created",
		"idx_decisions_created",
		"idx_learned_patterns_created",
	} {
		var name string
		if err := eng.ReadDB().QueryRow("SELECT name FROM sqlite_master WHERE type='index' AND name = ?", idx).Scan(&name); err != nil {
			t.Fatalf("expected index %s to exist: %v", idx, err)
		}
	}

	// Simulate a newer binary bumping user_version without breaking existing tables
	if _, err := eng.WriteDB().Exec(fmt.Sprintf("PRAGMA user_version = %d;", SchemaVersion+1)); err != nil {
		t.Fatalf("bump user_version: %v", err)
	}
	if err := eng.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := NewEngine(ws)
	if err != nil {
		t.Fatalf("reopen forward-compatible DB: %v", err)
	}
	defer reopened.Close()
	if reopened.SchemaWarning == "" {
		t.Fatalf("expected non-empty SchemaWarning for newer DB version")
	}
	var gotVer int
	if err := reopened.ReadDB().QueryRow("PRAGMA user_version;").Scan(&gotVer); err != nil || gotVer != SchemaVersion+1 {
		t.Fatalf("expected user_version to remain %d (never downgraded), got %d (err=%v)", SchemaVersion+1, gotVer, err)
	}

	// Simulate newer version with a missing required table -> must fail closed
	if _, err := reopened.WriteDB().Exec("DROP TABLE api_keys_meta;"); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	_ = reopened.Close()

	if _, err := NewEngine(ws); err == nil || !strings.Contains(err.Error(), "upgrade tether") {
		t.Fatalf("expected fail-closed upgrade error for incompatible newer DB, got: %v", err)
	}
}

func TestConcurrentNewEngineMigrations(t *testing.T) {
	ws := t.TempDir()
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			eng, err := NewEngine(ws)
			if err != nil {
				errs <- err
				return
			}
			_ = eng.Close()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent NewEngine failed: %v", err)
	}
}
