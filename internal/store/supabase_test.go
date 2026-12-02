package store

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSupabaseMirror(t *testing.T) {
	type req struct{ method, path, key, prefer, body string }
	got := make(chan req, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- req{r.Method, r.URL.RequestURI(), r.Header.Get("apikey"), r.Header.Get("Prefer"), string(b)}
		if r.Method == "GET" { // the table holds one row the board doesn't know, on the first page
			if r.URL.Query().Get("offset") == "0" {
				w.Write([]byte(`[{"task_id":"KB-OLD"}]`))
			} else {
				w.Write([]byte(`[]`))
			}
		}
	}))
	defer srv.Close()
	t.Setenv("AGENT_KANBAN_SUPABASE_URL", srv.URL+"/")
	t.Setenv("AGENT_KANBAN_SUPABASE_KEY", "secret")

	db, err := Open(filepath.Join(t.TempDir(), "k.db"), "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, _ := db.AddProject("Mirror", "")
	s, _ := db.Project(p.ID)
	task, _ := s.CreateTask("me", "ui", TaskInput{Title: "feature"})
	next := func() req {
		select {
		case r := <-got:
			return r
		case <-time.After(3 * time.Second):
			t.Fatal("no request to Supabase")
			return req{}
		}
	}

	s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr("# Plan")}) // storage is the board: nothing is pushed
	st, _ := getSettings(db.db, s.pid)
	st.PlanStorage = PlanStorageSupabase
	if err := s.SaveSettings("me", st); err != nil {
		t.Fatal(err)
	}
	r := next() // switching on pushes the existing plan
	if r.method != "POST" || r.path != "/rest/v1/kanban_plans?on_conflict=project,task_id" || r.key != "secret" || r.prefer == "" {
		t.Fatalf("backfill request: %+v", r)
	}
	var rows []planRow
	if json.Unmarshal([]byte(r.body), &rows) != nil || len(rows) != 1 || rows[0].TaskID != task.ID || rows[0].Plan != "# Plan" || rows[0].ProjectName != "Mirror" {
		t.Fatalf("backfill rows: %s", r.body)
	}
	prune := func(what string) { // a full send reads the table's ids page by page, then deletes the rows without a plan
		t.Helper()
		for _, want := range []string{"GET ?select=task_id&project=eq." + s.pid + "&order=task_id&offset=0", "GET ?select=task_id&project=eq." + s.pid + "&order=task_id&offset=1",
			"DELETE ?project=eq." + s.pid + "&task_id=in.%28%22KB-OLD%22%29"} {
			if r := next(); r.method+" "+strings.TrimPrefix(r.path, "/rest/v1/kanban_plans") != want {
				t.Fatalf("%s: got %s %s, want %s", what, r.method, r.path, want)
			}
		}
	}
	prune("backfill prune")

	s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr("# Plan v2")})
	if r = next(); json.Unmarshal([]byte(r.body), &rows) != nil || rows[0].PlanVersion != 2 || rows[0].PlanStatus != "awaiting" {
		t.Fatalf("revision: %s", r.body)
	}
	s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr("")})
	if r = next(); r.method != "DELETE" {
		t.Fatalf("removing the plan: %+v", r)
	}

	other, _ := s.CreateTask("me", "ui", TaskInput{Title: "other"})
	s.SetPlan("bot", "mcp", PlanInput{ID: other.ID, Body: ptr("# Other")})
	if r = next(); json.Unmarshal([]byte(r.body), &rows) != nil || len(rows) != 1 || rows[0].TaskID != other.ID {
		t.Fatalf("a new plan sends only its row: %s", r.body)
	}
	s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr("# Plan v3")})
	if r = next(); json.Unmarshal([]byte(r.body), &rows) != nil || len(rows) != 1 || rows[0].TaskID != task.ID {
		t.Fatalf("a revision sends only its row: %s", r.body)
	}
	if err := s.DeleteTask("me", "ui", task.ID); err != nil {
		t.Fatal(err)
	}
	if r = next(); r.method != "DELETE" || r.path != `/rest/v1/kanban_plans?project=eq.`+s.pid+`&task_id=in.%28%22`+task.ID+`%22%29` {
		t.Fatalf("deleting a task removes only its row: %+v", r)
	}
	select {
	case r := <-got:
		t.Fatalf("deleting a task re-sent other plans: %+v", r)
	case <-time.After(200 * time.Millisecond):
	}

	// off, then on again: the mirror may have missed changes meanwhile, so it resends every plan
	st.PlanStorage = ""
	s.SaveSettings("me", st)
	time.Sleep(100 * time.Millisecond) // let the off run forget what it sent
	st.PlanStorage = PlanStorageSupabase
	s.SaveSettings("me", st)
	if r = next(); r.method != "POST" || json.Unmarshal([]byte(r.body), &rows) != nil || len(rows) != 1 || rows[0].TaskID != other.ID {
		t.Fatalf("re-enable resend: %+v", r)
	}
	prune("re-enable prune")
}
