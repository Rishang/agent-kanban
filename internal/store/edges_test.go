package store

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Two agents claiming one task, or ticking different items at once: the decision is made inside the write.
func TestConcurrentTaskEdits(t *testing.T) {
	d := openTest(t, filepath.Join(t.TempDir(), "k.db"), nil)
	p, _ := d.AddProject("Race", "")
	s, _ := d.Project(p.ID)
	agents := []string{"a", "b", "c", "e"}
	for _, a := range agents {
		if err := s.JoinAgent(a); err != nil {
			t.Fatal(err)
		}
	}
	task, err := s.CreateTask("me", "ui", TaskInput{Title: "A", Checklist: agents})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	claimed := make([]error, len(agents))
	for i, a := range agents {
		wg.Go(func() {
			_, claimed[i] = s.UpdateTask(a, "mcp", TaskPatch{ID: task.ID, Assignee: &a, Claim: true})
			if _, err := s.UpdateTask(a, "mcp", TaskPatch{ID: task.ID, EditChecklist: func(cl []Check) ([]Check, error) {
				cl[i].Done = true
				return cl, nil
			}}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	won := 0
	for _, err := range claimed {
		if err == nil {
			won++
		}
	}
	got, _ := s.Task(task.ID)
	if won != 1 {
		t.Fatalf("%d agents claimed the task", won)
	}
	if slices.ContainsFunc(got.Checklist, func(c Check) bool { return !c.Done }) {
		t.Fatalf("a tick was lost: %+v", got.Checklist)
	}
}

// An agent can't delete a human-only sub-task through its parent.
func TestAgentDeleteHumanSubtask(t *testing.T) {
	d := openTest(t, filepath.Join(t.TempDir(), "k.db"), nil)
	p, _ := d.AddProject("H", "")
	s, _ := d.Project(p.ID)
	a, _ := s.CreateTask("me", "ui", TaskInput{Title: "A"})
	k, _ := s.CreateTask("me", "ui", TaskInput{Title: "K", Parent: a.ID, Human: true})
	if err := s.DeleteTask("bot", "mcp", a.ID); err == nil || !strings.Contains(err.Error(), k.ID) {
		t.Fatalf("agent delete: %v", err)
	}
	if err := s.DeleteTask("me", "ui", a.ID); err != nil {
		t.Fatal(err)
	}
}

func TestImportIDsAndColumns(t *testing.T) {
	d := openTest(t, filepath.Join(t.TempDir(), "k.db"), nil)
	root := t.TempDir()
	p, _ := d.AddProject("Imp", filepath.Join(root))
	s, _ := d.Project(p.ID)
	s.CreateTask("me", "ui", TaskInput{Title: "A"})
	old, err := s.Board()
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		s.CreateTask("me", "ui", TaskInput{Title: "later"})
	}
	bad := func(change func(*Task)) error {
		b := old
		b.Tasks = slices.Clone(old.Tasks)
		change(&b.Tasks[0])
		return s.Import("me", b)
	}
	if bad(func(t *Task) { t.ID = "../../../evil" }) == nil {
		t.Fatal("an id with a path was accepted")
	}
	if bad(func(t *Task) { t.Column = "nope" }) == nil {
		t.Fatal("an unknown column was accepted")
	}
	if err := s.Import("me", old); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CreateTask("me", "ui", TaskInput{Title: "new"}); n.ID != "KB-5" {
		t.Fatalf("the id after an old import was used before: %s", n.ID)
	}
	// ids that reach the board another way (state import, a synced board) stay inside the folder too
	dir := t.TempDir()
	if err := syncDir(dir, TicketDir, map[string][]byte{"../../evil.yml": []byte("x")}); err == nil {
		t.Fatal("syncDir wrote outside its folder")
	}
	if _, err := os.Stat(filepath.Join(dir, "evil.yml")); err == nil {
		t.Fatal("evil.yml was written")
	}
}

// Removing a member unassigns their tasks in every project, also in the bucket.
func TestRemoveMemberEveryProject(t *testing.T) {
	sc := &SyncConfig{URL: "file://" + t.TempDir(), Interval: time.Hour}
	path := filepath.Join(t.TempDir(), "k.db")
	d := openTest(t, path, sc)
	pa, _ := d.AddProject("A", "")
	pb, _ := d.AddProject("B", "")
	sa, _ := d.Project(pa.ID)
	sb, _ := d.Project(pb.ID)
	if err := sa.JoinAgent("bot"); err != nil {
		t.Fatal(err)
	}
	task, err := sb.CreateTask("me", "ui", TaskInput{Title: "B's", Assignee: "bot"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := sa.Board()
	if err := sa.SaveMembers("me", slices.DeleteFunc(b.Members, func(m Member) bool { return m.Name == "bot" })); err != nil {
		t.Fatal(err)
	}
	d.Close()
	d = openTest(t, path, sc)
	sb, _ = d.Project(pb.ID)
	if got, err := sb.Task(task.ID); err != nil || got.Assignee != "" {
		t.Fatalf("after a restart: assignee %q %v", got.Assignee, err)
	}
}

// Storage that refuses writes for a while: a board edit doesn't stay in the plan file, and a file edit made
// meanwhile is read once storage works again.
func TestPlanFileStorageDown(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only folder")
	}
	bucket, repo := t.TempDir(), t.TempDir()
	d := openTest(t, filepath.Join(t.TempDir(), "k.db"), &SyncConfig{URL: "file://" + bucket, Interval: time.Hour})
	p, _ := d.AddProject("P", repo)
	s, _ := d.Project(p.ID)
	a, _ := s.CreateTask("me", "ui", TaskInput{Title: "A"})
	set := func(body string) error {
		_, err := s.SetPlan("me", "ui", PlanInput{ID: a.ID, Body: &body})
		return err
	}
	if err := set("# v1"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Task(a.ID)
	file := filepath.Join(repo, got.PlanPath)
	before := readFile(t, file)
	down := func(off bool) {
		mode := os.FileMode(0o700)
		if off {
			mode = 0o500
		}
		if err := os.Chmod(filepath.Join(bucket, "projects"), mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { down(false) })

	down(true)
	if set("# refused") == nil {
		t.Fatal("the write was acknowledged")
	}
	if f := readFile(t, file); f != before {
		t.Fatalf("the refused text stayed in the file:\n%s", f)
	}
	if err := os.WriteFile(file, []byte("---\nstatus: awaiting\n---\n\n# from the repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.RefreshPlans()
	down(false)
	s.RefreshPlans()
	if got, _ := s.Task(a.ID); got.Plan != "# from the repo" {
		t.Fatalf("the repo edit was never read: %q", got.Plan)
	}
}
