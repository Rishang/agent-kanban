package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// planBoard is a project with n tasks, KB-1 to KB-n.
func planBoard(t *testing.T, db *DB, dir string, n int) (*Store, []string) {
	t.Helper()
	p, err := db.AddProject("Shared plans", dir)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := db.Project(p.ID)
	var ids []string
	for i := range n {
		task, err := s.CreateTask("me", "ui", TaskInput{Title: "task " + string(rune('a'+i))})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, task.ID)
	}
	return s, ids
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

// One plan on several tasks: one version, approval and set of comments, seen from each; on every storage.
func TestSharedPlan(t *testing.T) {
	for name, cfg := range map[string]func(t *testing.T) *SyncConfig{
		"sqlite": func(*testing.T) *SyncConfig { return nil },
		"folder": func(t *testing.T) *SyncConfig {
			return &SyncConfig{URL: "file://" + t.TempDir(), Interval: time.Second}
		},
		"postgres": pgTestConfig,
		"s3":       s3StoryConfig,
	} {
		t.Run(name, func(t *testing.T) {
			sc := cfg(t)
			path := ""
			if sc == nil {
				path = filepath.Join(t.TempDir(), "k.db")
			}
			s, id := planBoard(t, openTest(t, path, sc), "", 4)
			got := mustPlan(t, s, "mcp", PlanInput{ID: id[0], Body: ptr("# Plan\n\nstep one"), Tasks: []string{id[1], id[1], id[0]}})
			if got.PlanID != "KBP-5" {
				t.Fatalf("plan id = %q", got.PlanID)
			}
			// approved from the second task, revised through the plan's id: the same on both
			mustPlan(t, s, "ui", PlanInput{ID: id[1], Status: "approved", Version: 1})
			if a, _ := s.Task(id[0]); a.PlanStatus != "approved" || a.PlanApproved != 1 || a.PlanID != "KBP-5" {
				t.Fatalf("approval not shared: %+v", a)
			}
			if got = mustPlan(t, s, "mcp", PlanInput{ID: "KBP-5", Body: ptr("# Plan\n\nstep two")}); got.ID != id[0] || got.PlanVersion != 2 {
				t.Fatalf("by plan id: %+v", got)
			}
			if b, _ := s.Task(id[1]); b.PlanStatus != "awaiting" || !strings.Contains(b.Plan, "step two") {
				t.Fatalf("revision not shared: %+v", b)
			}

			// a passage comment made on one task and answered from the other, or by plan id, is one thread
			c, err := s.AddComment("me", "ui", CommentInput{ID: id[0], Text: "why?", Anchor: &Anchor{Quote: "step two"}})
			if err != nil || c.PlanVersion != 2 {
				t.Fatalf("comment: %+v %v", c, err)
			}
			for _, on := range []string{id[1], "KBP-5"} {
				if _, err := s.AddComment("bot", "mcp", CommentInput{ID: on, Text: "because", ReplyTo: c.ID}); err != nil {
					t.Fatalf("reply on %s: %v", on, err)
				}
			}
			s.AddComment("me", "ui", CommentInput{ID: id[1], Text: "only on b"})
			a, _ := s.Task(id[0])
			b, _ := s.Task(id[1])
			if len(a.Comments) != 3 || len(b.Comments) != 4 || b.Comments[3].Text != "only on b" {
				t.Fatalf("comments: a %+v\nb %+v", a.Comments, b.Comments)
			}
			if n, _ := s.CommentCounts(); n[id[0]] != 3 || n[id[1]] != 4 {
				t.Fatalf("counts: %v", n)
			}
			if err := s.ResolveComment("me", "ui", id[1], c.ID, true); err != nil {
				t.Fatal(err)
			}

			// at most one plan per task
			mustPlan(t, s, "ui", PlanInput{ID: id[2], Body: ptr("# Other")})
			if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: id[0], Tasks: []string{id[3], id[2]}}); err == nil || !strings.Contains(err.Error(), "already has a plan") {
				t.Fatalf("second plan on a task: %v", err)
			}
			if x, _ := s.Task(id[3]); x.PlanID != "" {
				t.Fatal("a refused link was half done")
			}
			// tasks alone links, and keeps version and date
			before, _ := s.Task(id[0])
			if got = mustPlan(t, s, "mcp", PlanInput{ID: id[0], Tasks: []string{id[3]}}); got.PlanVersion != 2 || got.PlanUpdated != before.PlanUpdated {
				t.Fatalf("link changed the plan: %+v", got)
			}
			if x, _ := s.Task(id[3]); x.PlanID != "KBP-5" || x.PlanStatus != "awaiting" {
				t.Fatalf("not linked: %+v", x)
			}

			// off one task, then off the last: the plan and its thread go back to that task, which keeps the numbering
			mustPlan(t, s, "mcp", PlanInput{ID: id[0], Body: ptr("")})
			if a, _ = s.Task(id[0]); a.PlanID != "" || a.Plan != "" || a.PlanStatus != "" || len(a.Comments) != 0 {
				t.Fatalf("task off the plan: %+v", a)
			}
			if err := s.DeleteTask("me", "ui", id[3]); err != nil {
				t.Fatal(err)
			}
			if b, _ = s.Task(id[1]); b.PlanID != "KBP-5" || len(b.Comments) != 4 {
				t.Fatalf("plan lost with one of its tasks: %+v", b)
			}
			mustPlan(t, s, "mcp", PlanInput{ID: id[1], Body: ptr("")})
			if b, _ = s.Task(id[1]); b.PlanID != "" || len(b.Comments) != 4 || count(t, s, "plans") != 1 {
				t.Fatalf("last task off the plan: %+v, %d plans", b, count(t, s, "plans"))
			}
			if got = mustPlan(t, s, "mcp", PlanInput{ID: id[1], Body: ptr("# New")}); got.PlanVersion != 3 || len(got.Comments) != 4 {
				t.Fatalf("new plan on the task: %+v", got)
			}
			// deleting the last task deletes its plan and the plan's comments
			s.DeleteTask("me", "ui", id[1])
			s.DeleteTask("me", "ui", id[2])
			if p, c := count(t, s, "plans"), count(t, s, "comments"); p != 0 || c != 0 {
				t.Fatalf("left behind: %d plans, %d comments", p, c)
			}
		})
	}
}

// Removing by plan id takes the plan off every task; an agent can't do that to a human-only task, nor link one.
func TestSharedPlanRemoveAndHuman(t *testing.T) {
	s, id := planBoard(t, openTest(t, filepath.Join(t.TempDir(), "k.db"), nil), "", 3)
	human := true
	s.UpdateTask("me", "ui", TaskPatch{ID: id[0], Human: &human})
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: id[1], Body: ptr("# P"), Tasks: []string{id[0]}}); err == nil || !strings.Contains(err.Error(), "human-only") {
		t.Fatalf("agent linked a human-only task: %v", err)
	}
	got := mustPlan(t, s, "ui", PlanInput{ID: id[0], Body: ptr("# P"), Tasks: []string{id[1], id[2]}})
	if lead := s.PlanTask(got.PlanID); lead != id[1] { // KB-1 is older, but agents can't touch it
		t.Fatalf("lead = %s", lead)
	}
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: got.PlanID, Body: ptr("")}); err == nil || !strings.Contains(err.Error(), "human-only") {
		t.Fatalf("agent removed a human-only task's plan: %v", err)
	}
	mustPlan(t, s, "ui", PlanInput{ID: got.PlanID, Body: ptr("")})
	for _, x := range id {
		if task, _ := s.Task(x); task.PlanID != "" || task.PlanVersion != 1 {
			t.Fatalf("still on the plan: %+v", task)
		}
	}
	if _, err := s.Task(got.PlanID); err == nil || count(t, s, "plans") != 0 {
		t.Fatalf("plan left: %v", err)
	}
}

// Plans written while they were part of their task get an id when the database is opened, and when a document or an
// export from then is loaded: text, approval and comments carry over, and two tasks never end up on one plan.
func TestAdoptOldPlans(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	db := openTest(t, path, nil)
	s, id := planBoard(t, db, "", 2)
	s.AddComment("me", "ui", CommentInput{ID: id[0], Text: "plain"})
	mustPlan(t, s, "ui", PlanInput{ID: id[0], Body: ptr("# P")})
	q, err := s.AddComment("me", "ui", CommentInput{ID: id[0], Text: "why", Anchor: &Anchor{Quote: "P"}})
	if err != nil {
		t.Fatal(err)
	}
	s.AddComment("me", "ui", CommentInput{ID: id[0], Text: "re", ReplyTo: q.ID})
	// back to how the version before stored it
	old := func() {
		for _, q := range []string{`UPDATE comments SET task_id='KB-1'`, `DELETE FROM plans`,
			`UPDATE tasks SET plan_id='',plan='# P',plan_status='approved',plan_version=4,plan_approved=4,plan_path='docs/p.md',plan_updated=99`} {
			if _, err := s.db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(s *Store, how string) {
		t.Helper()
		a, _ := s.Task(id[0])
		b, _ := s.Task(id[1])
		if a.PlanID == "" || b.PlanID == "" || a.PlanID == b.PlanID {
			t.Fatalf("%s: plan ids %q %q", how, a.PlanID, b.PlanID)
		}
		if a.Plan != "# P" || a.PlanStatus != "approved" || a.PlanVersion != 4 || a.PlanApproved != 4 || a.PlanPath != "docs/p.md" || a.PlanUpdated != 99 || len(a.Comments) != 3 {
			t.Fatalf("%s: %+v", how, a)
		}
		var on string
		s.db.QueryRow(`SELECT count(*) FROM comments WHERE task_id=?`, a.PlanID).Scan(&on)
		if on != "2" {
			t.Fatalf("%s: %s comments on the plan, want the thread's 2", how, on)
		}
	}
	old()
	docs, err := db.ExportState()
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Board()
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	db = openTest(t, path, nil)
	s, _ = db.Project(s.pid)
	check(s, "reopened")

	d2 := openTest(t, filepath.Join(t.TempDir(), "b.db"), nil)
	if err := d2.ImportState(docs); err != nil {
		t.Fatal(err)
	}
	s2, _ := d2.Project(s.pid)
	check(s2, "state import")

	for i := range b.Tasks { // an export file from then: the plan on the task, no planId
		b.Tasks[i].Plan, b.Tasks[i].PlanStatus, b.Tasks[i].PlanVersion, b.Tasks[i].PlanApproved, b.Tasks[i].PlanPath, b.Tasks[i].PlanUpdated = "# P", "approved", 4, 4, "docs/p.md", 99
	}
	if err := s2.Import("me", b); err != nil {
		t.Fatal(err)
	}
	check(s2, "board import")

	// an older server on the same database writes one: the next write here takes it in
	s = s2
	old()
	s.AddComment("me", "ui", CommentInput{ID: id[1], Text: "x"})
	if a, _ := s.Task(id[0]); a.PlanID == "" || a.Plan != "# P" {
		t.Fatalf("older server's plan: %+v", a)
	}
}

// A board export holds a shared plan on each of its tasks; importing it gives one plan and one copy of its thread.
func TestSharedPlanExportImport(t *testing.T) {
	db := openTest(t, filepath.Join(t.TempDir(), "k.db"), nil)
	s, id := planBoard(t, db, "", 2)
	mustPlan(t, s, "ui", PlanInput{ID: id[0], Body: ptr("# P"), Tasks: id[1:]})
	c, _ := s.AddComment("me", "ui", CommentInput{ID: id[0], Text: "why", Anchor: &Anchor{Quote: "P"}})
	s.AddComment("me", "ui", CommentInput{ID: id[1], Text: "re", ReplyTo: c.ID})
	s.AddComment("me", "ui", CommentInput{ID: id[1], Text: "own"})
	b, _ := s.Board()
	p2, _ := db.AddProject("Copy", "")
	s2, _ := db.Project(p2.ID)
	if err := s2.Import("me", b); err != nil {
		t.Fatal(err)
	}
	x, _ := s2.Task(id[0])
	y, _ := s2.Task(id[1])
	if x.PlanID != "KBP-3" || y.PlanID != "KBP-3" || len(x.Comments) != 2 || len(y.Comments) != 3 || count(t, s2, "comments") != 3 || x.Comments[1].ReplyTo != x.Comments[0].ID {
		t.Fatalf("import: %+v\n%+v", x, y)
	}
	if n, _ := s2.CreateTask("me", "ui", TaskInput{Title: "n"}); n.ID != "KB-4" {
		t.Fatalf("counter ignores plan ids: %s", n.ID)
	}
	b.Tasks[0].PlanID = id[1]
	if err := s2.Import("me", b); err == nil {
		t.Fatal("a plan with a task's id was imported")
	}
}

// Project files: linking a second task to the same file joins its plan instead of making a rival copy, the file's
// story: line follows one task, and an edit in the repo is one new version for both.
func TestSharedPlanFile(t *testing.T) {
	repo := t.TempDir()
	db := openTest(t, filepath.Join(t.TempDir(), "k.db"), nil)
	s, id := planBoard(t, db, repo, 3)
	st, _ := getSettings(s.db, s.pid)
	st.Storage = StorageFiles
	if err := s.SaveSettings("me", st); err != nil {
		t.Fatal(err)
	}
	st1 := inStory(t, s, id[0])
	inStory(t, s, id[1])
	file := filepath.Join(repo, "docs", "p.mdx")
	os.MkdirAll(filepath.Dir(file), 0o755)
	os.WriteFile(file, []byte("# P\n\none\n"), 0o644)
	a := mustPlan(t, s, "mcp", PlanInput{ID: id[0], Path: "docs/p.mdx"})
	mustPlan(t, s, "ui", PlanInput{ID: id[0], Status: "approved", Version: 1})
	b := mustPlan(t, s, "mcp", PlanInput{ID: id[1], Path: "docs/p.mdx"})
	if b.PlanID != a.PlanID || b.PlanStatus != "approved" || b.PlanVersion != 1 {
		t.Fatalf("same file, other plan: %+v", b)
	}
	if ev, _ := s.Events(1); ev[0].Action != "linked the plan of" || ev[0].TaskID != id[1] {
		t.Fatalf("event: %+v", ev[0])
	}
	if f := readFile(t, file); !strings.Contains(f, "story: "+st1.ID) || !strings.Contains(f, "status: approved") {
		t.Fatalf("file:\n%s", f)
	}
	os.WriteFile(file, []byte(strings.Replace(readFile(t, file), "one", "two", 1)), 0o644)
	s.RefreshPlans()
	x, _ := s.Task(id[0])
	y, _ := s.Task(id[1])
	if x.PlanVersion != 2 || y.PlanVersion != 2 || y.PlanStatus != "awaiting" {
		t.Fatalf("repo edit: %+v\n%+v", x, y)
	}
	if n := count(t, s, "plans"); n != 1 {
		t.Fatalf("%d plans on one file", n)
	}
	mustPlan(t, s, "mcp", PlanInput{ID: id[2], Body: ptr("# Mine")})
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: id[2], Path: "docs/p.mdx"}); err == nil || !strings.Contains(err.Error(), "its own plan") {
		t.Fatalf("a task with a plan took another's file: %v", err)
	}
	// both stories list the plan and count it once
	b2, _ := s.Board()
	for _, story := range b2.Stories {
		if story.Progress.Plans != 1 || !strings.Contains(readFile(t, filepath.Join(repo, StoryDir, story.ID+".yml")), "id: "+a.PlanID) {
			t.Fatalf("story %s: %+v", story.ID, story.Progress)
		}
	}
}

func TestRollupCountsSharedPlanOnce(t *testing.T) {
	r := StoryRollup([]Task{{ID: "KB-1", PlanID: "KBP-3", PlanStatus: "awaiting"}, {ID: "KB-2", PlanID: "KBP-3", PlanStatus: "awaiting"}, {ID: "KB-4", PlanID: "KBP-5", PlanStatus: "implemented"}}, nil)
	if r.Plans != 2 || r.PlansAwaiting != 1 || r.PlansImplemented != 1 || r.Tasks != 3 {
		t.Fatalf("rollup = %+v", r)
	}
}

// A board file from before stories and plans had their tables can still be exported, untouched, and moved.
func TestExportOldFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	db := openTest(t, path, nil)
	s, id := planBoard(t, db, "", 1)
	for _, q := range []string{`UPDATE tasks SET plan='# P',plan_status='approved',plan_version=1`, `DROP TABLE plans`, `DROP TABLE stories`} {
		if _, err := db.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	src, err := OpenSource(path, "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	docs, err := src.ExportState()
	if err != nil {
		t.Fatal(err)
	}
	to := openTest(t, filepath.Join(t.TempDir(), "b.db"), nil)
	if err := to.ImportState(docs); err != nil {
		t.Fatal(err)
	}
	s, _ = to.Project(s.pid)
	if got, _ := s.Task(id[0]); got.PlanID == "" || got.Plan != "# P" || got.PlanStatus != "approved" {
		t.Fatalf("moved plan: %+v", got)
	}
}
