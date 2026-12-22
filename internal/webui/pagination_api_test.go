package webui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/crossparties/tether/internal/core"
	"github.com/crossparties/tether/internal/mcp"
	"github.com/crossparties/tether/internal/pagination"
	"github.com/crossparties/tether/internal/snapshot"
)

func TestWebUIPaginationEndpointsContract(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ws := t.TempDir()

	// Seed files (mounted + hidden) and skills
	for i := 0; i < 5; i++ {
		if err := os.WriteFile(filepath.Join(ws, fmt.Sprintf("file_%02d.go", i)), []byte("package main\n"), 0o644); err != nil {
			t.Fatalf("write mounted file: %v", err)
		}
		if err := os.WriteFile(filepath.Join(ws, fmt.Sprintf(".env.secret_%02d", i)), []byte("KEY=1\n"), 0o600); err != nil {
			t.Fatalf("write hidden file: %v", err)
		}
	}
	for i := 0; i < 4; i++ {
		skillDir := filepath.Join(ws, ".agents", "skills", fmt.Sprintf("skill-%02d", i))
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			t.Fatalf("mkdir skill: %v", err)
		}
		if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\ndescription: Skill desc\n---\n# Skill\n"), 0o644); err != nil {
			t.Fatalf("write skill: %v", err)
		}
	}

	eng, err := core.NewEngine(ws)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	// Seed threads & events
	th, err := eng.CreateThread("th-main-page", "Main Page Thread", "code")
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	for i := 0; i < 4; i++ {
		if _, err := eng.CreateThread(fmt.Sprintf("th-extra-%d", i), fmt.Sprintf("Extra %d", i), "code"); err != nil {
			t.Fatalf("CreateThread extra: %v", err)
		}
	}
	for i := 1; i <= 7; i++ {
		if _, err := eng.AppendThreadEvent(core.ConversationEvent{
			ThreadID:    th.ID,
			Role:        "user",
			PayloadJSON: fmt.Sprintf(`{"content":"hello %d"}`, i),
		}); err != nil {
			t.Fatalf("AppendThreadEvent: %v", err)
		}
	}

	// Seed crews & crew messages
	for i := 0; i < 3; i++ {
		cid := fmt.Sprintf("crew-%d", i)
		if err := eng.CreateCrewSession(core.CrewSession{
			ID:             cid,
			ParentThreadID: th.ID,
			Name:           fmt.Sprintf("Crew %d", i),
		}); err != nil {
			t.Fatalf("CreateCrewSession: %v", err)
		}
	}
	for i := 1; i <= 5; i++ {
		if _, err := eng.AppendThreadEvent(core.ConversationEvent{
			ThreadID:    th.ID,
			CrewID:      "crew-0",
			Role:        "assistant",
			PayloadJSON: fmt.Sprintf(`{"content":"crew msg %d"}`, i),
		}); err != nil {
			t.Fatalf("AppendThreadEvent crew: %v", err)
		}
	}

	// Seed memory, todos, grants, diffs, mcp
	for i := 0; i < 4; i++ {
		_ = eng.AddDecision("arch", fmt.Sprintf("decision-%d", i), "reason")
		_ = eng.AddPattern("go", fmt.Sprintf("pattern-%d", i))
		id, _ := eng.AddTodo(fmt.Sprintf("todo-%d", i), "")
		if i == 0 {
			_ = eng.CompleteTodo(int(id))
		}
		_ = eng.AddApprovalGrant(fmt.Sprintf("sub-%d", i), "path")
	}

	snap := snapshot.New(ws)
	for i := 1; i <= 3; i++ {
		f := filepath.Join(ws, fmt.Sprintf("file_%02d.go", i))
		_ = snap.Capture(fmt.Sprintf("turn-%02d", i), f)
		_ = os.WriteFile(f, []byte(fmt.Sprintf("package main // turn %d\n", i)), 0o644)
	}

	srv, err := NewServer(Config{Engine: eng, Version: "0.4.0-test"})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(t.Context()) })

	// Seed 3 MCP servers
	reg := srv.activeRegistry()
	for i := 0; i < 3; i++ {
		_, err := reg.AddServer(mcp.ExternalMCPConfig{
			Name:      fmt.Sprintf("srv-%d", i),
			Scope:     mcp.ScopeProject,
			Transport: mcp.TransportStdio,
			Command:   "echo",
			Enabled:   false,
		})
		if err != nil {
			t.Fatalf("AddServer: %v", err)
		}
	}

	// Auth cookie
	authReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/auth?token="+srv.BootstrapToken(), nil)
	authReq.Host = "127.0.0.1"
	authRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(authRec, authReq)
	cookies := authRec.Result().Cookies()

	getJSON := func(path string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil)
		req.Host = "127.0.0.1"
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s -> %d: %s", path, rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return out
	}

	decodePage := func(raw any) pagination.OffsetMeta {
		b, _ := json.Marshal(raw)
		var m pagination.OffsetMeta
		_ = json.Unmarshal(b, &m)
		return m
	}
	decodeCursor := func(raw any) pagination.CursorMeta {
		b, _ := json.Marshal(raw)
		var m pagination.CursorMeta
		_ = json.Unmarshal(b, &m)
		return m
	}

	// 1. Thread events cursor
	ev1 := getJSON("/api/v1/threads/" + th.ID + "/events?limit=3")
	ev1Meta := decodeCursor(ev1["page"])
	if ev1Meta.Total != 7 || !ev1Meta.HasMore || ev1Meta.NextBeforeSeq == 0 {
		t.Fatalf("events page 1 meta = %+v", ev1Meta)
	}
	ev2 := getJSON(fmt.Sprintf("/api/v1/threads/%s/events?limit=3&before_seq=%d", th.ID, ev1Meta.NextBeforeSeq))
	ev2Meta := decodeCursor(ev2["page"])
	if !ev2Meta.HasMore || ev2Meta.NextBeforeSeq >= ev1Meta.NextBeforeSeq {
		t.Fatalf("events page 2 meta = %+v", ev2Meta)
	}

	// 2. Crew messages cursor
	cm1 := getJSON("/api/v1/crews/crew-0/messages?limit=2")
	cm1Meta := decodeCursor(cm1["page"])
	if cm1Meta.Total != 5 || !cm1Meta.HasMore || cm1Meta.NextBeforeSeq == 0 {
		t.Fatalf("crew messages meta = %+v", cm1Meta)
	}

	// 3. Threads offset + active_thread
	th1 := getJSON("/api/v1/threads?limit=2&offset=0")
	th1Meta := decodePage(th1["page"])
	if th1Meta.Total < 5 || !th1Meta.HasMore || th1["active_thread"] == nil {
		t.Fatalf("threads meta = %+v active_thread=%v", th1Meta, th1["active_thread"])
	}

	// 4. Diffs offset + skip git on offset>0
	df1 := getJSON("/api/v1/diffs?limit=2&offset=0")
	df1Meta := decodePage(df1["page"])
	if df1Meta.Total != 3 || !df1Meta.HasMore {
		t.Fatalf("diffs page 1 meta = %+v", df1Meta)
	}
	df2 := getJSON("/api/v1/diffs?limit=2&offset=2")
	df2Meta := decodePage(df2["page"])
	if df2Meta.Total != 3 || df2Meta.HasMore {
		t.Fatalf("diffs page 2 meta = %+v", df2Meta)
	}

	// 5. Mounts dual offset + scope=mounted
	mt1 := getJSON("/api/v1/mounts?limit=2&offset=0&scope=mounted")
	mtFilesMeta := decodePage(mt1["files_page"])
	mtHiddenMeta := decodePage(mt1["unmounted_page"])
	if mtFilesMeta.Total < 5 || !mtFilesMeta.HasMore {
		t.Fatalf("mounts files_page = %+v", mtFilesMeta)
	}
	if len(mt1["unmounted_files"].([]any)) != 0 || mtHiddenMeta.Total < 5 {
		t.Fatalf("expected scope=mounted to omit unmounted items while keeping total, got %v / %+v", mt1["unmounted_files"], mtHiddenMeta)
	}

	// 6. Memory dual offset + kind filter
	mem1 := getJSON("/api/v1/memory?kind=decisions&decisions_limit=2&decisions_offset=0")
	decMeta := decodePage(mem1["decisions_page"])
	if decMeta.Total != 4 || !decMeta.HasMore || len(mem1["patterns"].([]any)) != 0 {
		t.Fatalf("memory kind=decisions = %+v / patterns=%v", decMeta, mem1["patterns"])
	}

	// 7. Crews offset
	cr1 := getJSON("/api/v1/crews?all=1&limit=2&offset=0")
	crMeta := decodePage(cr1["page"])
	if crMeta.Total != 3 || !crMeta.HasMore {
		t.Fatalf("crews meta = %+v", crMeta)
	}

	// 8. Todos offset + pending/completed totals
	td1 := getJSON("/api/v1/todos?all=1&limit=2&offset=0")
	tdMeta := decodePage(td1["page"])
	if tdMeta.Total != 4 || !tdMeta.HasMore || td1["pending_total"].(float64) != 3 || td1["completed_total"].(float64) != 1 {
		t.Fatalf("todos = meta:%+v pending:%v completed:%v", tdMeta, td1["pending_total"], td1["completed_total"])
	}

	// 9. Grants offset
	gr1 := getJSON("/api/v1/grants?limit=2&offset=0")
	grMeta := decodePage(gr1["page"])
	if grMeta.Total != 4 || !grMeta.HasMore {
		t.Fatalf("grants meta = %+v", grMeta)
	}

	// 10. MCP offset
	mc1 := getJSON("/api/v1/mcp?limit=2&offset=0")
	mcMeta := decodePage(mc1["page"])
	if mcMeta.Total != 3 || !mcMeta.HasMore {
		t.Fatalf("mcp meta = %+v", mcMeta)
	}

	// 11. Skills offset
	sk1 := getJSON("/api/v1/skills?limit=2&offset=0")
	skMeta := decodePage(sk1["page"])
	if skMeta.Total != 4 || !skMeta.HasMore {
		t.Fatalf("skills meta = %+v", skMeta)
	}

	// 12. Visibility=visible filter excludes process tool spam and turn_id returns per-turn slice
	if _, err := eng.AppendThreadEvent(core.ConversationEvent{
		ThreadID:    th.ID,
		TurnID:      "turn-vis-check",
		Role:        "tool",
		Visibility:  "process",
		Channel:     "background",
		ToolName:    "read_file",
		PayloadJSON: `{"role":"tool","tool_call_id":"t1","content":"noisy output"}`,
	}); err != nil {
		t.Fatalf("AppendThreadEvent tool: %v", err)
	}
	visRes := getJSON("/api/v1/threads/" + th.ID + "/events?visibility=visible&limit=20")
	visMeta := decodePage(visRes["page"])
	if visMeta.Total != 7 {
		t.Fatalf("visibility=visible total = %d, want 7 (excluding tool process row)", visMeta.Total)
	}
	turnRes := getJSON("/api/v1/threads/" + th.ID + "/events?turn_id=turn-vis-check")
	if evs, ok := turnRes["events"].([]any); !ok || len(evs) != 1 {
		t.Fatalf("turn_id filter returned %v, want 1 event", turnRes["events"])
	}
}
