package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// planBoard is a project with n tasks, KB-1 to KB-n.
func planBoard(t *testing.T, db *DB, dir string, n int) *Store {
	t.Helper()
	p, err := db.AddProject("Shared plans", dir)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := db.Project(p.ID)
	for range n {
		if _, err := s.CreateTask("me", "ui", TaskInput{Title: "task"}); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func mustPlan(t *testing.T, s *Store, via string, in PlanInput) Task {
	t.Helper()
	got, err := s.SetPlan("who", via, in)
	if err != nil {
		t.Fatalf("SetPlan %+v: %v", in, err)
	}
	return got
}

func count(t *testing.T, s *Store, table string) (n int) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT count(*) FROM `+table+` WHERE project=?`, s.pid).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return
}

// One plan on several tasks: one version, approval and set of comments, until the last task leaves it. Also on
// Postgres, for its SQL; TestStoryStateProviders covers plans on the other storages.
func TestSharedPlan(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { sharedPlan(t, openTest(t, filepath.Join(t.TempDir(), "k.db"), nil)) })
	t.Run("postgres", func(t *testing.T) { sharedPlan(t, openTest(t, "", pgTestConfig(t))) })
}

func sharedPlan(t *testing.T, db *DB) {
	s := planBoard(t, db, "", 4)
	mustPlan(t, s, "mcp", PlanInput{ID: "KB-1", Body: ptr("# P\n\nstep one"), Tasks: []string{"KB-2", "KB-2", "KB-1"}})
	// approved from the second task, revised through the plan's id: the same on both
	mustPlan(t, s, "ui", PlanInput{ID: "KB-2", Status: "approved", Version: 1})
	if a, _ := s.Task("KB-1"); a.PlanID != "KBP-5" || a.PlanStatus != "approved" {
		t.Fatalf("approval not shared: %+v", a)
	}
	mustPlan(t, s, "mcp", PlanInput{ID: "KBP-5", Body: ptr("# P\n\nstep two")})
	if b, _ := s.Task("KB-2"); b.PlanStatus != "awaiting" || b.PlanVersion != 2 {
		t.Fatalf("revision not shared: %+v", b)
	}

	// a passage comment made on one task and answered from the other, or by plan id, is one thread
	c, err := s.AddComment("me", "ui", CommentInput{ID: "KB-1", Text: "why?", Anchor: &Anchor{Quote: "step two"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, on := range []string{"KB-2", "KBP-5"} {
		if _, err := s.AddComment("bot", "mcp", CommentInput{ID: on, Text: "because", ReplyTo: c.ID}); err != nil {
			t.Fatalf("reply on %s: %v", on, err)
		}
	}
	s.AddComment("me", "ui", CommentInput{ID: "KB-2", Text: "only on KB-2"})
	if n, _ := s.CommentCounts(); n["KB-1"] != 3 || n["KB-2"] != 4 {
		t.Fatalf("comments: %v", n)
	}
	if err := s.ResolveComment("me", "ui", "KB-2", c.ID, true); err != nil {
		t.Fatal(err)
	}

	// at most one plan per task; tasks alone puts one on the plan
	mustPlan(t, s, "ui", PlanInput{ID: "KB-3", Body: ptr("# Other")})
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: "KB-1", Tasks: []string{"KB-4", "KB-3"}}); err == nil || !strings.Contains(err.Error(), "already has a plan") {
		t.Fatalf("second plan on a task: %v", err)
	}
	mustPlan(t, s, "mcp", PlanInput{ID: "KB-1", Tasks: []string{"KB-4"}})
	if x, _ := s.Task("KB-4"); x.PlanID != "KBP-5" || x.PlanVersion != 2 {
		t.Fatalf("not linked: %+v", x)
	}

	// it outlives the tasks that leave; the last one keeps its thread and numbering, and takes them along when deleted
	mustPlan(t, s, "mcp", PlanInput{ID: "KB-1", Body: ptr("")})
	s.DeleteTask("me", "ui", "KB-4")
	if a, _ := s.Task("KB-1"); a.PlanID != "" || len(a.Comments) != 0 {
		t.Fatalf("task off the plan: %+v", a)
	}
	mustPlan(t, s, "mcp", PlanInput{ID: "KB-2", Body: ptr("")})
	if n := count(t, s, "plans"); n != 1 {
		t.Fatalf("%d plans after the last task left one of two", n)
	}
	if got := mustPlan(t, s, "mcp", PlanInput{ID: "KB-2", Body: ptr("# New")}); got.PlanVersion != 3 || len(got.Comments) != 4 {
		t.Fatalf("new plan on the last task: %+v", got)
	}
	s.DeleteTask("me", "ui", "KB-2")
	s.DeleteTask("me", "ui", "KB-3")
	if p, c := count(t, s, "plans"), count(t, s, "comments"); p != 0 || c != 0 {
		t.Fatalf("left behind: %d plans, %d comments", p, c)
	}
}

// An agent can't put a human-only task on a plan or take it off; removing by plan id takes the plan off every task.
func TestSharedPlanHuman(t *testing.T) {
	s := planBoard(t, openTest(t, filepath.Join(t.TempDir(), "k.db"), nil), "", 2)
	human := true
	s.UpdateTask("me", "ui", TaskPatch{ID: "KB-1", Human: &human})
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: "KB-2", Body: ptr("# P"), Tasks: []string{"KB-1"}}); err == nil {
		t.Fatal("agent linked a human-only task")
	}
	id := mustPlan(t, s, "ui", PlanInput{ID: "KB-1", Body: ptr("# P"), Tasks: []string{"KB-2"}}).PlanID
	if lead := s.PlanTask(id); lead != "KB-2" { // KB-1 is older, but agents can't touch it
		t.Fatalf("lead = %s", lead)
	}
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: id, Body: ptr("")}); err == nil {
		t.Fatal("agent removed a human-only task's plan")
	}
	mustPlan(t, s, "ui", PlanInput{ID: id, Body: ptr("")})
	if a, _ := s.Task("KB-1"); a.PlanID != "" || count(t, s, "plans") != 0 {
		t.Fatalf("plan left: %+v", a)
	}
}

// Plans from when a plan was part of its task get an id wherever such a board comes in, with their approval and thread.
func TestAdoptOldPlans(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	db := openTest(t, path, nil)
	s := planBoard(t, db, "", 2)
	s.AddComment("me", "ui", CommentInput{ID: "KB-1", Text: "plain"})
	mustPlan(t, s, "ui", PlanInput{ID: "KB-1", Body: ptr("# P")})
	q, _ := s.AddComment("me", "ui", CommentInput{ID: "KB-1", Text: "why", Anchor: &Anchor{Quote: "P"}})
	s.AddComment("me", "ui", CommentInput{ID: "KB-1", Text: "re", ReplyTo: q.ID})
	b, _ := s.Board()
	old := func(s *Store, also ...string) { // back to how the version before stored it
		for _, q := range append([]string{`UPDATE comments SET task_id='KB-1'`, `DELETE FROM plans`,
			`UPDATE tasks SET plan_id='',plan='# P',plan_status='approved',plan_version=4,plan_approved=4,plan_path='p.md',plan_updated=99`}, also...) {
			if _, err := s.db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(s *Store, how string) {
		t.Helper()
		a, _ := s.Task("KB-1")
		b, _ := s.Task("KB-2")
		if a.PlanID == "" || b.PlanID == "" || a.PlanID == b.PlanID {
			t.Fatalf("%s: plan ids %q %q", how, a.PlanID, b.PlanID)
		}
		if a.Plan != "# P" || a.PlanStatus != "approved" || a.PlanVersion != 4 || a.PlanApproved != 4 || a.PlanPath != "p.md" || a.PlanUpdated != 99 || len(a.Comments) != 3 {
			t.Fatalf("%s: %+v", how, a)
		}
		if on, _ := itemComments(s.db, s.pid, a.PlanID, ""); len(on) != 2 {
			t.Fatalf("%s: %d comments on the plan, want the thread's 2", how, len(on))
		}
	}

	// a file from before the tables: exported as it is, then opened
	old(s, `DROP TABLE plans`, `DROP TABLE stories`)
	db.Close()
	src, err := OpenSource(path, "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	docs, err := src.ExportState()
	src.Close()
	if err != nil {
		t.Fatal(err)
	}
	reopened, _ := openTest(t, path, nil).Project(s.pid)
	check(reopened, "reopened")

	d2 := openTest(t, filepath.Join(t.TempDir(), "b.db"), nil)
	if err := d2.ImportState(docs); err != nil {
		t.Fatal(err)
	}
	s2, _ := d2.Project(s.pid)
	check(s2, "state import")

	for i := range b.Tasks { // a board export: the plan on the task, no planId
		x := &b.Tasks[i]
		x.PlanID, x.Plan, x.PlanStatus, x.PlanVersion, x.PlanApproved, x.PlanPath, x.PlanUpdated = "", "# P", "approved", 4, 4, "p.md", 99
	}
	if err := s2.Import("me", b); err != nil {
		t.Fatal(err)
	}
	check(s2, "board import")

	old(s2) // an older server on the same database: the next write here takes its plans in
	s2.UpdateTask("me", "ui", TaskPatch{ID: "KB-2", Title: ptr("x")})
	check(s2, "older server")
}

// A board export holds a shared plan on each of its tasks; importing it gives one plan and one copy of its thread.
func TestSharedPlanImport(t *testing.T) {
	s := planBoard(t, openTest(t, filepath.Join(t.TempDir(), "k.db"), nil), "", 2)
	mustPlan(t, s, "ui", PlanInput{ID: "KB-1", Body: ptr("# P"), Tasks: []string{"KB-2"}})
	c, _ := s.AddComment("me", "ui", CommentInput{ID: "KB-1", Text: "why", Anchor: &Anchor{Quote: "P"}})
	s.AddComment("me", "ui", CommentInput{ID: "KB-2", Text: "re", ReplyTo: c.ID})
	s.AddComment("me", "ui", CommentInput{ID: "KB-2", Text: "own"})
	b, _ := s.Board()
	if err := s.Import("me", b); err != nil {
		t.Fatal(err)
	}
	n, _ := s.CommentCounts()
	if y, _ := s.Task("KB-2"); y.PlanID != "KBP-3" || n["KB-1"] != 2 || n["KB-2"] != 3 || count(t, s, "comments") != 3 {
		t.Fatalf("import: %+v, comments %v", y, n)
	}
	b.Tasks[0].PlanID = "KB-2"
	if err := s.Import("me", b); err == nil {
		t.Fatal("a plan with a task's id was imported")
	}
}

// Project files: a second task on the same file joins its plan instead of making a rival copy, the file's story: line
// is the lead task's, and an edit in the repo is one new version for both.
func TestSharedPlanFile(t *testing.T) {
	repo := t.TempDir() // a project with a folder keeps plans as files
	s := planBoard(t, openTest(t, filepath.Join(t.TempDir(), "k.db"), nil), repo, 3)
	story := inStory(t, s, "KB-1")
	file := filepath.Join(repo, "p.mdx")
	os.WriteFile(file, []byte("# P\n\none\n"), 0o644)
	a := mustPlan(t, s, "mcp", PlanInput{ID: "KB-1", Path: "p.mdx"})
	mustPlan(t, s, "ui", PlanInput{ID: "KB-1", Status: "approved", Version: 1})
	if b := mustPlan(t, s, "mcp", PlanInput{ID: "KB-2", Path: "p.mdx"}); b.PlanID != a.PlanID || b.PlanStatus != "approved" || b.PlanVersion != 1 {
		t.Fatalf("same file, other plan: %+v", b)
	}
	text := readFile(t, file)
	if !strings.Contains(text, "story: "+story.ID) || !strings.Contains(text, "status: approved") {
		t.Fatalf("file:\n%s", text)
	}
	os.WriteFile(file, []byte(strings.Replace(text, "one", "two", 1)), 0o644)
	s.RefreshPlans()
	if b, _ := s.Task("KB-2"); b.PlanVersion != 2 || b.PlanStatus != "awaiting" || count(t, s, "plans") != 1 {
		t.Fatalf("repo edit: %+v", b)
	}
	mustPlan(t, s, "mcp", PlanInput{ID: "KB-3", Body: ptr("# Mine")})
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: "KB-3", Path: "p.mdx"}); err == nil || !strings.Contains(err.Error(), "its own plan") {
		t.Fatalf("a task with a plan took another's file: %v", err)
	}
	s.UpdateTask("me", "ui", TaskPatch{ID: "KB-2", Story: &story.ID})
	if b, _ := s.Board(); b.Stories[0].Progress.Tasks != 2 || b.Stories[0].Progress.Plans != 1 {
		t.Fatalf("a story counts a shared plan once: %+v", b.Stories[0].Progress)
	}
}
