package store

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSupabaseMirror(t *testing.T) {
	type req struct{ method, path, key, prefer, body string }
	got, tickets := make(chan req, 8), make(chan req, 64) // requests to the plans and the tickets table
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ch := got
		if strings.HasPrefix(r.URL.Path, "/rest/v1/kanban_tickets") {
			ch = tickets
		}
		ch <- req{r.Method, r.URL.RequestURI(), r.Header.Get("apikey"), r.Header.Get("Prefer"), string(b)}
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
	story := inStory(t, s, task.ID)
	from := func(ch chan req) req {
		t.Helper()
		select {
		case r := <-ch:
			return r
		case <-time.After(3 * time.Second):
			t.Fatal("no request to Supabase")
			return req{}
		}
	}
	next := func() req { return from(got) }

	s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr("# Plan")}) // storage is the board: nothing is pushed
	st, _ := getSettings(db.db, s.pid)
	st.Storage = StorageSupabase
	if err := s.SaveSettings("me", st); err != nil {
		t.Fatal(err)
	}
	r := next() // switching on pushes the existing plan
	if r.method != "POST" || r.path != "/rest/v1/kanban_plans?on_conflict=project,task_id" || r.key != "secret" || r.prefer == "" {
		t.Fatalf("backfill request: %+v", r)
	}
	var rows []planRow
	if json.Unmarshal([]byte(r.body), &rows) != nil || len(rows) != 1 || rows[0].TaskID != task.ID || rows[0].Plan != "# Plan" || rows[0].ProjectName != "Mirror" || rows[0].Story != story.ID {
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
	// the open ticket goes to its own table, as its ticket file reads, and the stray row there goes too
	var trows []ticketRow
	if r := from(tickets); r.method != "POST" || r.path != "/rest/v1/kanban_tickets?on_conflict=project,task_id" ||
		json.Unmarshal([]byte(r.body), &trows) != nil || len(trows) != 1 || trows[0].TaskID != task.ID || trows[0].Story != story.ID ||
		!strings.Contains(trows[0].Ticket, "title: feature") || !strings.Contains(trows[0].Ticket, "story: "+story.ID) {
		t.Fatalf("ticket backfill: %+v", r)
	}
	for _, want := range []string{"GET", "GET", "DELETE"} {
		if r := from(tickets); r.method != want {
			t.Fatalf("ticket prune: got %s %s, want %s", r.method, r.path, want)
		}
	}

	s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr("# Plan v2")})
	if r = next(); json.Unmarshal([]byte(r.body), &rows) != nil || rows[0].PlanVersion != 2 || rows[0].PlanStatus != "awaiting" {
		t.Fatalf("revision: %s", r.body)
	}
	s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr("")})
	if r = next(); r.method != "DELETE" {
		t.Fatalf("removing the plan: %+v", r)
	}

	other, _ := s.CreateTask("me", "ui", TaskInput{Title: "other"})
	otherStory := inStory(t, s, other.ID)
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
	tr := from(tickets)
	for tr.method == "POST" { // ticket rows follow every change of their task
		tr = from(tickets)
	}
	if tr.method != "DELETE" || !strings.Contains(tr.path, task.ID) {
		t.Fatalf("deleting a task removes its ticket row: %+v", tr)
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
	st.Storage = ""
	s.SaveSettings("me", st)
	time.Sleep(100 * time.Millisecond) // let the off run forget what it sent
	st.Storage = StorageSupabase
	s.SaveSettings("me", st)
	if r = next(); r.method != "POST" || json.Unmarshal([]byte(r.body), &rows) != nil || len(rows) != 1 || rows[0].TaskID != other.ID {
		t.Fatalf("re-enable resend: %+v", r)
	}
	prune("re-enable prune")

	// deleting a story keeps its plans: their rows are sent again without the story
	if err := s.DeleteStory("me", "ui", otherStory.ID); err != nil {
		t.Fatal(err)
	}
	if r = next(); r.method != "POST" || json.Unmarshal([]byte(r.body), &rows) != nil || len(rows) != 1 || rows[0].TaskID != other.ID || rows[0].Story != "" {
		t.Fatalf("deleting a story re-sends its plans' rows: %+v", r)
	}

	// deleting the project removes its rows
	if _, err := db.AddProject("Second", ""); err != nil {
		t.Fatal(err)
	}
	if err := db.RemoveProject(p.ID); err != nil {
		t.Fatal(err)
	}
	if r = next(); r.method != "DELETE" || r.path != "/rest/v1/kanban_plans?project=eq."+p.ID {
		t.Fatalf("deleting the project: %+v", r)
	}
}

// Settings saved before plans and tickets shared one Storage choice (or by such a build on a synced machine) keep
// a mode that deletes nothing, and saving writes the old settings back for those builds.
func TestLegacyStorage(t *testing.T) {
	for raw, want := range map[string]string{
		`{"planStorage":"supabase","ticketStorage":"files"}`: StorageFiles,
		`{"planStorage":"supabase"}`:                         StorageSupabase,
		`{"ticketStorage":"files"}`:                          StorageFiles,
		`{"storage":"supabase","planStorage":"files"}`:       StorageSupabase,
		`{"storage":"","planStorage":"supabase"}`:            "", // picking SQLite in the UI, which echoes the old keys back
		`{"prefix":"KB"}`:                                    "",
	} {
		var st Settings
		if err := json.Unmarshal([]byte(raw), &st); err != nil || st.Storage != want {
			t.Errorf("%s: storage %q (%v), want %q", raw, st.Storage, err, want)
		}
	}
	for mode, want := range map[string][3]string{ // storage, planStorage, ticketStorage
		StorageFiles:    {"files", "files", "files"},
		StorageSupabase: {"supabase", "supabase", ""},
		"":              {"", "", ""},
	} {
		b, _ := json.Marshal(Settings{Storage: mode})
		var got struct{ Storage, PlanStorage, TicketStorage string }
		json.Unmarshal(b, &got)
		if g := [3]string{got.Storage, got.PlanStorage, got.TicketStorage}; g != want {
			t.Errorf("%q saves as %s, want %q", mode, b, want)
		}
	}

	// Saving other settings from the UI (which need not echo the old keys) keeps an older build's two choices.
	db, err := Open(filepath.Join(t.TempDir(), "k.db"), "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, _ := db.AddProject("Old", "")
	s, _ := db.Project(p.ID)
	putMeta(db.db, "settings:"+p.ID, json.RawMessage(`{"prefix":"KB","planStorage":"supabase","ticketStorage":"files"}`))
	if st, _ := getSettings(db.db, p.ID); !st.oldMixed || st.Storage != StorageFiles {
		t.Fatalf("mixed old settings: %+v", st)
	}
	s.SaveSettings("me", Settings{Prefix: "NEW", Storage: StorageFiles})
	var raw string
	db.db.QueryRow(`SELECT value FROM meta WHERE key=?`, "settings:"+p.ID).Scan(&raw)
	var got struct{ PlanStorage, TicketStorage string }
	json.Unmarshal([]byte(raw), &got)
	if got.PlanStorage != StorageSupabase || got.TicketStorage != StorageFiles {
		t.Errorf("save rewrote old builds' choices: %s", raw)
	}
	if st, _ := getSettings(db.db, p.ID); st.oldMixed {
		t.Error("still warns after a new build saved the settings")
	}
}

// A table that fails (here: the tickets table was never created) is retried after mirrorRetry, not on every
// write, and the plans keep flowing meanwhile.
func TestSupabaseMissingTable(t *testing.T) {
	var mu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		hits[r.Method+" "+r.URL.Path]++
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "kanban_plans") { // runs may batch plans: count rows
			var rows []planRow
			b, _ := io.ReadAll(r.Body)
			json.Unmarshal(b, &rows)
			hits["plan rows"] += len(rows)
		}
		if strings.HasPrefix(r.URL.Path, "/rest/v1/kanban_tickets") {
			http.Error(w, `{"message":"relation does not exist"}`, 404)
		} else if r.Method == "GET" {
			w.Write([]byte(`[]`))
		}
	}))
	defer srv.Close()
	t.Setenv("AGENT_KANBAN_SUPABASE_URL", srv.URL)
	t.Setenv("AGENT_KANBAN_SUPABASE_KEY", "secret")
	db, err := Open(filepath.Join(t.TempDir(), "k.db"), "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, _ := db.AddProject("Missing", "")
	s, _ := db.Project(p.ID)
	st, _ := getSettings(db.db, s.pid)
	st.Storage = StorageSupabase
	s.SaveSettings("me", st)
	for i := range 3 {
		task, _ := s.CreateTask("me", "ui", TaskInput{Title: fmt.Sprint("t", i)})
		s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr("# Plan")})
	}
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if n := hits["GET /rest/v1/kanban_tickets"] + hits["POST /rest/v1/kanban_tickets"]; n != 1 {
		t.Errorf("missing tickets table tried %d times, want once per %s", n, mirrorRetry)
	}
	if n := hits["plan rows"]; n != 3 {
		t.Errorf("%d plan rows sent, want 3 (each new plan once)", n)
	}
}

// Switching to Supabase without its settings is refused, and the board says what is missing.
func TestSupabaseNeedsSetup(t *testing.T) {
	t.Setenv("AGENT_KANBAN_SUPABASE_URL", "")
	t.Setenv("AGENT_KANBAN_SUPABASE_KEY", "")
	d := openTest(t, filepath.Join(t.TempDir(), "k.db"), nil)
	p, _ := d.AddProject("p", "")
	s, _ := d.Project(p.ID)
	st, _ := getSettings(s.db, s.pid)
	st.Storage = StorageSupabase
	if err := s.SaveSettings("me", st); err == nil {
		t.Fatal("switched to Supabase without its settings")
	}
	if st, _ := getSettings(s.db, s.pid); st.Storage == StorageSupabase {
		t.Fatal("storage changed anyway")
	}
	if b, _ := s.Board(); b.Supabase == "" {
		t.Fatal("board doesn't say Supabase needs setting up")
	}
}
