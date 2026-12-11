package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// inStory puts tasks in a new story, so they can have plans. The story takes the next number, after the tasks.
func inStory(t *testing.T, s *Store, ids ...string) Story {
	t.Helper()
	st, err := s.CreateStory("me", "ui", StoryInput{Title: "story"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := s.UpdateTask("me", "ui", TaskPatch{ID: id, Story: &st.ID}); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func ptrS(s string) *string { return &s }

// storyScenario is the behaviour every storage provider must give stories the same way.
func storyScenario(t *testing.T, d *DB) {
	p, err := d.AddProject("Stories", "")
	if err != nil {
		t.Fatal(err)
	}
	s, _ := d.Project(p.ID)
	a, _ := s.CreateTask("me", "ui", TaskInput{Title: "API"})

	// ids come from the task counter: a story never takes a task's id
	st, err := s.CreateStory("claude", "mcp", StoryInput{Title: "  Search  ", Description: "find things", Labels: []string{"feature"}})
	if err != nil || st.ID != "KB-2" || st.Title != "Search" || st.Status != "open" {
		t.Fatalf("create: %+v %v", st, err)
	}
	if b, _ := s.CreateTask("me", "ui", TaskInput{Title: "UI"}); b.ID != "KB-3" {
		t.Fatalf("task after a story: %s", b.ID)
	}
	if _, err := s.CreateStory("me", "ui", StoryInput{Title: "x", Labels: []string{"nope"}}); err == nil {
		t.Fatal("unknown label accepted")
	}

	// a plan needs a story
	body := "# Plan"
	if _, err := s.SetPlan("claude", "mcp", PlanInput{ID: a.ID, Body: &body}); err == nil || !strings.Contains(err.Error(), "not in a story") {
		t.Fatalf("plan without a story: %v", err)
	}
	if _, err := s.UpdateTask("me", "ui", TaskPatch{ID: a.ID, Story: ptrS("KB-99")}); err == nil {
		t.Fatal("unknown story accepted")
	}
	if _, err := s.UpdateTask("claude", "mcp", TaskPatch{ID: a.ID, Story: &st.ID}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.SetPlan("claude", "mcp", PlanInput{ID: a.ID, Body: &body}); err != nil || got.Story != st.ID {
		t.Fatalf("plan in a story: %+v %v", got, err)
	}
	if _, err := s.UpdateTask("me", "ui", TaskPatch{ID: a.ID, Story: ptrS("")}); err == nil || !strings.Contains(err.Error(), "has a plan") {
		t.Fatalf("planned task left its story: %v", err)
	}

	// sub-tasks have their parent's story, and follow it
	k, err := s.CreateTask("claude", "mcp", TaskInput{Title: "endpoint", Parent: a.ID})
	if err != nil || k.Story != st.ID {
		t.Fatalf("sub-task story: %+v %v", k, err)
	}
	other, _ := s.CreateStory("me", "ui", StoryInput{Title: "Other"})
	if _, err := s.CreateTask("me", "ui", TaskInput{Title: "x", Parent: a.ID, Story: other.ID}); err == nil {
		t.Fatal("sub-task in another story than its parent")
	}
	if _, err := s.UpdateTask("me", "ui", TaskPatch{ID: k.ID, Story: &other.ID}); err == nil || !strings.Contains(err.Error(), "sub-task") {
		t.Fatalf("sub-task moved alone: %v", err)
	}
	if _, err := s.UpdateTask("me", "ui", TaskPatch{ID: a.ID, Story: &other.ID}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Task(k.ID); got.Story != other.ID {
		t.Fatalf("sub-task didn't follow its parent: %q", got.Story)
	}
	if _, err := s.UpdateTask("me", "ui", TaskPatch{ID: a.ID, Story: &st.ID}); err != nil {
		t.Fatal(err)
	}
	ts, _ := s.StoryTasks(st.ID)
	if len(ts) != 2 {
		t.Fatalf("story tasks: %d", len(ts))
	}

	// only people set the status
	if _, err := s.UpdateStory("claude", "mcp", StoryPatch{ID: st.ID, Status: ptrS("done")}); err == nil || !strings.Contains(err.Error(), "human") {
		t.Fatalf("agent set the status: %v", err)
	}
	if got, err := s.UpdateStory("claude", "mcp", StoryPatch{ID: st.ID, Title: ptrS("Search v2")}); err != nil || got.Title != "Search v2" {
		t.Fatalf("agent title edit: %+v %v", got, err)
	}
	if _, err := s.UpdateStory("me", "ui", StoryPatch{ID: st.ID, Status: ptrS("shipped")}); err == nil {
		t.Fatal("unknown status accepted")
	}
	if got, err := s.UpdateStory("me", "ui", StoryPatch{ID: st.ID, Status: ptrS("in-progress")}); err != nil || got.Status != "in-progress" {
		t.Fatalf("status: %+v %v", got, err)
	}

	// delete: refused while it has plans unless confirmed; then the plans go, the tasks stay
	if err := s.DeleteStory("me", "ui", st.ID, false); err == nil || !strings.Contains(err.Error(), a.ID) {
		t.Fatalf("delete with a plan, unconfirmed: %v", err)
	}
	if got, _ := s.Story(st.ID); got.ID == "" {
		t.Fatal("unconfirmed delete removed the story")
	}
	if err := s.DeleteStory("me", "ui", st.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Story(st.ID); err == nil {
		t.Fatal("story still there")
	}
	got, err := s.Task(a.ID)
	if err != nil || got.Plan != "" || got.PlanStatus != "" || got.Story != "" || got.PlanVersion != 1 {
		t.Fatalf("task after its story was deleted: %+v %v", got, err)
	}
	if kid, _ := s.Task(k.ID); kid.Story != "" {
		t.Fatalf("sub-task still in the deleted story: %q", kid.Story)
	}
	if err := s.DeleteStory("me", "ui", other.ID, false); err != nil { // no plans: no confirmation needed
		t.Fatal(err)
	}
	b, _ := s.Board()
	if len(b.Stories) != 0 || len(b.Tasks) != 3 {
		t.Fatalf("board after deletes: %d stories, %d tasks", len(b.Stories), len(b.Tasks))
	}
}

func TestStoriesSQLite(t *testing.T) {
	storyScenario(t, openTest(t, filepath.Join(t.TempDir(), "k.db"), nil))
}

func TestStoriesFolder(t *testing.T) {
	sc := &SyncConfig{URL: "file://" + t.TempDir(), Interval: time.Second}
	storyScenario(t, openTest(t, filepath.Join(t.TempDir(), "k.db"), sc))
}

func TestStoriesPostgres(t *testing.T) {
	sc := pgTestConfig(t)
	storyScenario(t, openTest(t, "", sc))
}

// Two Postgres servers creating stories at once get distinct ids.
func TestStoriesPostgresConcurrent(t *testing.T) {
	sc := pgTestConfig(t)
	a, b := openTest(t, "", sc), openTest(t, "", sc)
	p, _ := a.AddProject("Race", "")
	sa, _ := a.Project(p.ID)
	sb, _ := b.Project(p.ID)
	ids := make(chan string, 20)
	errs := make(chan error, 20)
	for range 10 {
		for _, s := range []*Store{sa, sb} {
			go func() {
				st, err := s.CreateStory("me", "ui", StoryInput{Title: "s"})
				ids <- st.ID
				errs <- err
			}()
		}
	}
	seen := map[string]bool{}
	for range 20 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
		id := <-ids
		if seen[id] {
			t.Fatalf("id %s given twice", id)
		}
		seen[id] = true
	}
}

// A server that doesn't hold the object store's lock refuses story writes.
func TestStoriesReadOnly(t *testing.T) {
	sc := &SyncConfig{URL: "file://" + t.TempDir(), Interval: time.Second}
	a := openTest(t, filepath.Join(t.TempDir(), "k.db"), sc)
	p, _ := a.AddProject("Locked", "")
	sa, _ := a.Project(p.ID)
	st, err := sa.CreateStory("me", "ui", StoryInput{Title: "mine"})
	if err != nil {
		t.Fatal(err)
	}
	syncNow(t, a)
	b := openTest(t, filepath.Join(t.TempDir(), "k.db"), sc)
	sb, _ := b.Project(p.ID)
	if got, err := sb.Story(st.ID); err != nil || got.Title != "mine" {
		t.Fatalf("reader sees the story: %+v %v", got, err)
	}
	if _, err := sb.CreateStory("me", "ui", StoryInput{Title: "x"}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("create: %v", err)
	}
	if _, err := sb.UpdateStory("me", "ui", StoryPatch{ID: st.ID, Title: ptrS("y")}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("update: %v", err)
	}
	if err := sb.DeleteStory("me", "ui", st.ID, true); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("delete: %v", err)
	}
}

// Plans from before stories get one when the board opens, once; sub-tasks join their parent's.
func TestStoryMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	d := openTest(t, path, nil)
	p, _ := d.AddProject("Old", "")
	s, _ := d.Project(p.ID)
	a, _ := s.CreateTask("me", "ui", TaskInput{Title: "Big feature"})
	k, _ := s.CreateTask("me", "ui", TaskInput{Title: "part", Parent: a.ID})
	lone, _ := s.CreateTask("me", "ui", TaskInput{Title: "Lone sub plan"})
	k2, _ := s.CreateTask("me", "ui", TaskInput{Title: "planned sub", Parent: lone.ID})
	// as an older build left them: plans, no stories
	for _, id := range []string{a.ID, k2.ID} {
		if _, err := d.db.Exec(`UPDATE tasks SET plan='# p', plan_status='approved', plan_version=2, plan_approved=2 WHERE project=? AND id=?`, p.ID, id); err != nil {
			t.Fatal(err)
		}
	}
	d.Close()

	check := func() []Story {
		t.Helper()
		d := openTest(t, path, nil)
		s, _ := d.Project(p.ID)
		stories, _ := s.Stories()
		ta, _ := s.Task(a.ID)
		tk, _ := s.Task(k.ID)
		tl, _ := s.Task(lone.ID)
		tk2, _ := s.Task(k2.ID)
		if len(stories) != 2 || ta.Story == "" || tk.Story != ta.Story || tl.Story == "" || tk2.Story != tl.Story || ta.Story == tl.Story {
			t.Fatalf("migration: %+v / %q %q %q %q", stories, ta.Story, tk.Story, tl.Story, tk2.Story)
		}
		if ta.Plan != "# p" || ta.PlanStatus != "approved" || ta.PlanVersion != 2 || ta.PlanApproved != 2 {
			t.Fatalf("plan changed by the migration: %+v", ta)
		}
		if titles := stories[0].Title + "," + stories[1].Title; titles != "Big feature,Lone sub plan" {
			t.Fatalf("story titles: %s", titles)
		}
		d.Close()
		return stories
	}
	first := check()
	if again := check(); again[0].ID != first[0].ID || again[1].ID != first[1].ID {
		t.Fatalf("second open changed the stories: %+v → %+v", first, again)
	}
}

// Stories go through state export/import; documents are version 2; a newer version is refused; a version 1
// document (no stories) imports and its plans get one.
func TestStoryState(t *testing.T) {
	a := openTest(t, filepath.Join(t.TempDir(), "a.db"), nil)
	p, _ := a.AddProject("S", "")
	s, _ := a.Project(p.ID)
	task, _ := s.CreateTask("me", "ui", TaskInput{Title: "t"})
	st := inStory(t, s, task.ID)
	docs, err := a.ExportState()
	if err != nil {
		t.Fatal(err)
	}
	if docs[1].Version != 2 || len(docs[1].Rows["stories"]) != 1 {
		t.Fatalf("doc: v%d, %d stories", docs[1].Version, len(docs[1].Rows["stories"]))
	}
	b := openTest(t, filepath.Join(t.TempDir(), "b.db"), nil)
	if err := b.ImportState(docs); err != nil {
		t.Fatal(err)
	}
	sb, _ := b.Project(p.ID)
	if got, _ := sb.Task(task.ID); got.Story != st.ID {
		t.Fatalf("story link lost: %q", got.Story)
	}
	if n, _ := sb.CreateStory("me", "ui", StoryInput{Title: "n"}); n.ID != "KB-3" {
		t.Fatalf("counter after import: %s", n.ID)
	}

	newer := docs[1]
	newer.Version = StateVersion + 1
	if err := b.ImportState([]State{newer}); err == nil || !strings.Contains(err.Error(), "upgrade") {
		t.Fatalf("newer document: %v", err)
	}

	old := docs[1]
	old.Version = 1
	old.Rows = map[string][]map[string]any{}
	for k, v := range docs[1].Rows {
		old.Rows[k] = v
	}
	delete(old.Rows, "stories")
	var tasks []map[string]any
	for _, r := range docs[1].Rows["tasks"] {
		c := map[string]any{}
		for k, v := range r {
			if k != "story" {
				c[k] = v
			}
		}
		c["plan"], c["plan_status"], c["plan_version"] = "# p", "awaiting", int64(1)
		tasks = append(tasks, c)
	}
	old.Rows["tasks"] = tasks
	c := openTest(t, filepath.Join(t.TempDir(), "c.db"), nil)
	if err := c.ImportState([]State{old}); err != nil {
		t.Fatal(err)
	}
	sc, _ := c.Project(p.ID)
	if got, _ := sc.Task(task.ID); got.Story == "" || got.Plan != "# p" {
		t.Fatalf("v1 plan not given a story: %+v", got)
	}
}

// Project files: tickets and plan front matter name the story, every story has a file, and deleting a story
// leaves its plan files in the repo, unlinked.
func TestStoryFiles(t *testing.T) {
	d := openTest(t, filepath.Join(t.TempDir(), "k.db"), nil)
	repo := t.TempDir()
	p, _ := d.AddProject("Files", repo)
	s, _ := d.Project(p.ID)
	a, _ := s.CreateTask("me", "ui", TaskInput{Title: "Search"})
	st := inStory(t, s, a.ID)
	body := "# Search"
	got, err := s.SetPlan("me", "ui", PlanInput{ID: a.ID, Body: &body})
	if err != nil || got.PlanPath == "" {
		t.Fatalf("plan: %+v %v", got, err)
	}
	read := func(rel string) string { b, _ := os.ReadFile(filepath.Join(repo, rel)); return string(b) }
	if f := read(got.PlanPath); !strings.Contains(f, "story: "+st.ID) {
		t.Fatalf("plan front matter:\n%s", f)
	}
	if f := read(TicketDir + "/" + a.ID + ".yml"); !strings.Contains(f, "story: "+st.ID) {
		t.Fatalf("ticket:\n%s", f)
	}
	sf := read(StoryDir + "/" + st.ID + ".yml")
	if f, err := ParseTicket([]byte(sf)); err != nil || f.ID != st.ID || !strings.Contains(sf, "plan_file: "+got.PlanPath) || !strings.Contains(sf, "0/1 plans implemented") {
		t.Fatalf("story file:\n%s", sf)
	}

	// a hand edit of the story in the plan file is put back; the body edit becomes a new version
	os.WriteFile(filepath.Join(repo, got.PlanPath), []byte("---\nstatus: awaiting\nstory: KB-77\n---\n\n# Search v2\n"), 0o644)
	s.RefreshPlans()
	if f := read(got.PlanPath); !strings.Contains(f, "story: "+st.ID) {
		t.Fatalf("hand-edited story kept:\n%s", f)
	}
	if t2, _ := s.Task(a.ID); t2.Story != st.ID || t2.PlanVersion != 2 {
		t.Fatalf("after file edit: story %q v%d", t2.Story, t2.PlanVersion)
	}

	if err := s.DeleteStory("me", "ui", st.ID, true); err != nil {
		t.Fatal(err)
	}
	if read(got.PlanPath) == "" {
		t.Fatal("plan file deleted with the story")
	}
	if _, err := os.Stat(filepath.Join(repo, StoryDir, st.ID+".yml")); err == nil {
		t.Fatal("story file left behind")
	}
	if t2, _ := s.Task(a.ID); t2.PlanPath != "" || t2.Plan != "" {
		t.Fatalf("plan still linked: %+v", t2)
	}
}

// A board JSON export from before stories imports, and its plans get a story; one with stories round-trips.
func TestStoryBoardImport(t *testing.T) {
	d := openTest(t, filepath.Join(t.TempDir(), "k.db"), nil)
	p, _ := d.AddProject("I", "")
	s, _ := d.Project(p.ID)
	a, _ := s.CreateTask("me", "ui", TaskInput{Title: "A"})
	st := inStory(t, s, a.ID)
	body := "# p"
	s.SetPlan("me", "ui", PlanInput{ID: a.ID, Body: &body})
	b, _ := s.Board()
	if err := s.Import("me", b); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Task(a.ID); got.Story != st.ID || got.Plan != "# p" {
		t.Fatalf("round trip: %+v", got)
	}
	bad := b
	bad.Stories = nil
	if err := s.Import("me", bad); err == nil {
		t.Fatal("task pointing at a missing story imported")
	}
	old := b
	old.Stories = nil
	old.Tasks = append([]Task(nil), b.Tasks...)
	for i := range old.Tasks {
		old.Tasks[i].Story = ""
	}
	if err := s.Import("me", old); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Task(a.ID); got.Story == "" {
		t.Fatal("imported plan has no story")
	}
}
