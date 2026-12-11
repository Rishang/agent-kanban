package store

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestSupabaseLive runs the plan side of the mirror against a real Supabase (e.g. self-hosted with docker compose), with the
// kanban_plans table from the README. It writes rows under a fresh project id and removes them at the end.
// Run: AGENT_KANBAN_SUPABASE_LIVE=1 AGENT_KANBAN_SUPABASE_URL=… AGENT_KANBAN_SUPABASE_KEY=… go test -run SupabaseLive ./internal/store
func TestSupabaseLive(t *testing.T) {
	if os.Getenv("AGENT_KANBAN_SUPABASE_LIVE") != "1" {
		t.Skip("set AGENT_KANBAN_SUPABASE_LIVE=1 with AGENT_KANBAN_SUPABASE_URL and _KEY to run against a real Supabase")
	}
	sink := mirrorSink(StorageSupabase)
	if sink == nil {
		t.Fatal("AGENT_KANBAN_SUPABASE_URL and AGENT_KANBAN_SUPABASE_KEY must be set")
	}
	db, err := Open(filepath.Join(t.TempDir(), "k.db"), "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, _ := db.AddProject("Live mirror", "")
	s, _ := db.Project(p.ID)
	defer sink.Delete(sink.plans, p.ID, nil)
	defer sink.Delete(sink.tickets, p.ID, nil)

	rows := func() map[string]planRow {
		req, _ := http.NewRequest("GET", fmt.Sprintf("%s/rest/v1/%s?project=eq.%s", sink.url, sink.plans, url.QueryEscape(p.ID)), nil)
		req.Header.Set("apikey", sink.key)
		req.Header.Set("Authorization", "Bearer "+sink.key)
		resp, err := supabaseHTTP.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var rs []planRow
		if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&rs) != nil {
			t.Fatalf("read rows: %s", resp.Status)
		}
		m := map[string]planRow{}
		for _, r := range rs {
			m[r.TaskID] = r
		}
		return m
	}
	// the mirror sends in the background: wait for the table to reach the expected state
	waitFor := func(what string, ok func(map[string]planRow) bool) {
		t.Helper()
		var got map[string]planRow
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(150 * time.Millisecond) {
			if got = rows(); ok(got) {
				return
			}
		}
		t.Fatalf("%s: table has %+v", what, got)
	}

	a, _ := s.CreateTask("me", "ui", TaskInput{Title: "Alpha"})
	b, _ := s.CreateTask("me", "ui", TaskInput{Title: "Beta"})
	inStory(t, s, a.ID, b.ID)
	s.SetPlan("bot", "mcp", PlanInput{ID: a.ID, Body: ptr("# Alpha\n\nquotes \" and 'unicode' ✓, (parens), commas, and a\nnew line")})

	st, _ := getSettings(db.db, s.pid)
	st.Storage = StorageSupabase
	if err := s.SaveSettings("me", st); err != nil {
		t.Fatal(err)
	}
	waitFor("switch on sends the existing plan", func(m map[string]planRow) bool {
		r, ok := m[a.ID]
		return len(m) == 1 && ok && r.ProjectName == "Live mirror" && r.PlanVersion == 1 && r.PlanStatus == "awaiting" &&
			r.Plan == "# Alpha\n\nquotes \" and 'unicode' ✓, (parens), commas, and a\nnew line"
	})

	s.SetPlan("bot", "mcp", PlanInput{ID: b.ID, Body: ptr("# Beta")})
	s.SetPlan("me", "ui", PlanInput{ID: a.ID, Status: PlanApproved, Version: 1})
	waitFor("a new plan and an approval", func(m map[string]planRow) bool {
		return len(m) == 2 && m[b.ID].Plan == "# Beta" && m[a.ID].PlanStatus == PlanApproved && m[a.ID].PlanApproved == 1
	})

	s.SetPlan("bot", "mcp", PlanInput{ID: a.ID, Body: ptr("")})
	waitFor("removing a plan deletes only its row", func(m map[string]planRow) bool {
		_, gone := m[a.ID]
		return len(m) == 1 && !gone && m[b.ID].PlanVersion == 1
	})

	html := "<!doctype html><html><body><h1>Gamma</h1></body></html>"
	c, _ := s.CreateTask("me", "ui", TaskInput{Title: "Gamma"})
	inStory(t, s, c.ID)
	s.SetPlan("bot", "mcp", PlanInput{ID: c.ID, Body: &html})
	if err := s.DeleteTask("me", "ui", b.ID); err != nil {
		t.Fatal(err)
	}
	waitFor("an html plan, and deleting a task", func(m map[string]planRow) bool {
		return len(m) == 1 && m[c.ID].PlanFormat == "html" && m[c.ID].Plan == html
	})

	// rows the board doesn't know (left by another run, or edited in Supabase) go on the next full send
	if err := sink.Save(sink.plans, raw([]planRow{{Project: p.ID, TaskID: "KB-999", Title: "stray"}})); err != nil {
		t.Fatal(err)
	}
	st.Storage = ""
	s.SaveSettings("me", st)
	time.Sleep(200 * time.Millisecond)
	st.Storage = StorageSupabase
	s.SaveSettings("me", st)
	waitFor("switching back on prunes stray rows", func(m map[string]planRow) bool {
		_, stray := m["KB-999"]
		return len(m) == 1 && !stray
	})

	// thousands of stray rows: more than one page to list (max rows 1000) and too many ids for one delete URL
	var many []planRow
	for i := range 2500 {
		many = append(many, planRow{Project: p.ID, TaskID: fmt.Sprintf("KB-%d", 10000+i), Title: "stray"})
	}
	if err := sink.Save(sink.plans, raw(many)); err != nil {
		t.Fatal(err)
	}
	if ids, err := sink.IDs(sink.plans, p.ID); err != nil || len(ids) != 2501 {
		t.Fatalf("IDs across pages: %d %v", len(ids), err)
	}
	st.Storage = ""
	s.SaveSettings("me", st)
	time.Sleep(200 * time.Millisecond)
	st.Storage = StorageSupabase
	s.SaveSettings("me", st)
	waitFor("pruning 2,500 stray rows", func(m map[string]planRow) bool {
		_, ok := m[c.ID]
		return len(m) == 1 && ok
	})
}

// raw is rows as Save takes them.
func raw(rows []planRow) []json.RawMessage {
	out := make([]json.RawMessage, len(rows))
	for i, r := range rows {
		out[i], _ = json.Marshal(r)
	}
	return out
}
