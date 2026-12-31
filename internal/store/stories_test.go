package store

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// inStory puts tasks in a new story. The story takes the next number, after the tasks.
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
	if err != nil || st.ID != "KBS-2" || st.Title != "Search" || st.Status != "open" || st.Comments == nil {
		t.Fatalf("create: %+v %v", st, err)
	}
	if b, _ := s.CreateTask("me", "ui", TaskInput{Title: "UI"}); b.ID != "KB-3" {
		t.Fatalf("task after a story: %s", b.ID)
	}
	if _, err := s.CreateStory("me", "ui", StoryInput{Title: "x", Labels: []string{"nope"}}); err == nil {
		t.Fatal("unknown label accepted")
	}

	// a plan needs no story; a task with one joins and leaves stories freely
	body := "# Plan"
	if got, err := s.SetPlan("claude", "mcp", PlanInput{ID: a.ID, Body: &body}); err != nil || got.Story != "" {
		t.Fatalf("plan without a story: %+v %v", got, err)
	}
	if _, err := s.UpdateTask("me", "ui", TaskPatch{ID: a.ID, Story: ptrS("KB-99")}); err == nil {
		t.Fatal("unknown story accepted")
	}
	if _, err := s.UpdateTask("claude", "mcp", TaskPatch{ID: a.ID, Story: &st.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTask("me", "ui", TaskPatch{ID: a.ID, Story: ptrS("")}); err != nil {
		t.Fatalf("planned task can't leave its story: %v", err)
	}
	if got, err := s.UpdateTask("me", "ui", TaskPatch{ID: a.ID, Story: &st.ID}); err != nil || got.Story != st.ID || got.Plan != body {
		t.Fatalf("planned task into a story: %+v %v", got, err)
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
	// an agent can't move a parent whose human-only sub-tasks would follow it
	on, off := true, false
	if _, err := s.UpdateTask("me", "ui", TaskPatch{ID: k.ID, Human: &on}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTask("claude", "mcp", TaskPatch{ID: a.ID, Story: &st.ID}); err == nil || !strings.Contains(err.Error(), k.ID) {
		t.Fatalf("agent moved a human-only sub-task: %v", err)
	}
	if got, _ := s.Task(k.ID); got.Story != other.ID {
		t.Fatalf("human-only sub-task moved: %q", got.Story)
	}
	if _, err := s.UpdateTask("me", "ui", TaskPatch{ID: k.ID, Human: &off}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTask("me", "ui", TaskPatch{ID: a.ID, Story: &st.ID}); err != nil {
		t.Fatal(err)
	}
	all, _ := s.Tasks()
	if ts := ByStory(all)[st.ID]; len(ts) != 2 {
		t.Fatalf("story tasks: %d", len(ByStory(all)[st.ID]))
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

	// delete: the tasks stay, with their plans, and leave the story
	kidPlan := "# kid plan"
	if _, err := s.SetPlan("me", "ui", PlanInput{ID: k.ID, Body: &kidPlan}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteStory("me", "ui", st.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Story(st.ID); err == nil {
		t.Fatal("story still there")
	}
	got, err := s.Task(a.ID)
	if err != nil || got.Plan != body || got.Story != "" {
		t.Fatalf("task after its story was deleted: %+v %v", got, err)
	}
	if sub, _ := s.Task(k.ID); sub.Story != "" || sub.Plan != kidPlan {
		t.Fatalf("sub-task after its story was deleted: %+v", sub)
	}
	if err := s.DeleteStory("me", "ui", other.ID); err != nil {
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

// TestStoriesS3Live runs the scenario on a real S3 server, as TestObjectAdapterS3Live does.
// s3StoryConfig is a fresh prefix of the live S3 bucket in AGENT_KANBAN_S3_LIVE; it skips without one.
func s3StoryConfig(t *testing.T) *SyncConfig {
	raw := os.Getenv("AGENT_KANBAN_S3_LIVE")
	if raw == "" {
		t.Skip("set AGENT_KANBAN_S3_LIVE to an s3:// url")
	}
	return &SyncConfig{URL: strings.Replace(raw, "?", "-stories-"+time.Now().Format("150405.000")+"?", 1), Interval: time.Second}
}

func TestStoriesS3Live(t *testing.T) {
	storyScenario(t, openTest(t, filepath.Join(t.TempDir(), "k.db"), s3StoryConfig(t)))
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
	if err := sb.DeleteStory("me", "ui", st.ID); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("delete: %v", err)
	}
}

// v1Doc is doc as a version 1 export: no stories table, no story column.
func v1Doc(doc State) State {
	old := State{Version: 1, Project: doc.Project, Rows: map[string][]map[string]any{}}
	for k, v := range doc.Rows {
		if k != "stories" {
			old.Rows[k] = v
		}
	}
	var tasks []map[string]any
	for _, r := range doc.Rows["tasks"] {
		c := map[string]any{}
		for k, v := range r {
			if k != "story" {
				c[k] = v
			}
		}
		tasks = append(tasks, c)
	}
	old.Rows["tasks"] = tasks
	return old
}

// Stories go through state export/import; documents have the current version; a newer version is refused; a version 1
// document (no stories) imports.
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
	if docs[1].Version != StateVersion || len(docs[1].Rows["stories"]) != 1 {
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
	if n, _ := sb.CreateStory("me", "ui", StoryInput{Title: "n"}); n.ID != "KBS-3" {
		t.Fatalf("counter after import: %s", n.ID)
	}

	newer := docs[1]
	newer.Version = StateVersion + 1
	if err := b.ImportState([]State{newer}); err == nil || !strings.Contains(err.Error(), "upgrade") {
		t.Fatalf("newer document: %v", err)
	}

	old := v1Doc(docs[1])
	for _, r := range old.Rows["tasks"] {
		r["plan"], r["plan_status"], r["plan_version"] = "# p", "awaiting", int64(1)
	}
	c := openTest(t, filepath.Join(t.TempDir(), "c.db"), nil)
	if err := c.ImportState([]State{old}); err != nil {
		t.Fatal(err)
	}
	sc, _ := c.Project(p.ID)
	if got, _ := sc.Task(task.ID); got.Story != "" || got.Plan != "# p" {
		t.Fatalf("v1 task: %+v", got)
	}
}

// Stories survive state export and import between providers: SQLite → each provider → SQLite.
func TestStoryStateProviders(t *testing.T) {
	a := openTest(t, filepath.Join(t.TempDir(), "a.db"), nil)
	p, _ := a.AddProject("S", "")
	s, _ := a.Project(p.ID)
	task, _ := s.CreateTask("me", "ui", TaskInput{Title: "t"})
	st := inStory(t, s, task.ID)
	body := "# p"
	if _, err := s.SetPlan("me", "ui", PlanInput{ID: task.ID, Body: &body}); err != nil {
		t.Fatal(err)
	}
	targets := map[string]func(t *testing.T) *SyncConfig{
		"folder": func(t *testing.T) *SyncConfig {
			return &SyncConfig{URL: "file://" + t.TempDir(), Interval: time.Second}
		},
		"postgres": pgTestConfig,
		"s3":       s3StoryConfig,
	}
	check := func(t *testing.T, d *DB) []State {
		t.Helper()
		ds, _ := d.Project(p.ID)
		got, err := ds.Task(task.ID)
		if err != nil || got.Story != st.ID || got.Plan != "# p" {
			t.Fatalf("task: %+v %v", got, err)
		}
		if sts, _ := ds.Stories(); len(sts) != 1 || sts[0].ID != st.ID || sts[0].Title != st.Title {
			t.Fatalf("stories: %+v", sts)
		}
		docs, err := d.ExportState()
		if err != nil {
			t.Fatal(err)
		}
		return docs
	}
	docs := check(t, a)
	for name, cfg := range targets {
		t.Run(name, func(t *testing.T) {
			mid := openTest(t, filepath.Join(t.TempDir(), "m.db"), cfg(t))
			if err := mid.ImportState(docs); err != nil {
				t.Fatal(err)
			}
			back := openTest(t, filepath.Join(t.TempDir(), "b.db"), nil)
			if err := back.ImportState(check(t, mid)); err != nil {
				t.Fatal(err)
			}
			check(t, back)
		})
	}
}

// Project files: tickets and plan front matter name the story, every story has a file, and deleting a story
// keeps its plans and their files, without their story: line.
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

	if err := s.DeleteStory("me", "ui", st.ID); err != nil {
		t.Fatal(err)
	}
	if f := read(got.PlanPath); !strings.Contains(f, "# Search v2") || !strings.Contains(f, "status: awaiting") || strings.Contains(f, "story:") {
		t.Fatalf("plan file after the delete (kept, without its story):\n%s", f)
	}
	if _, err := os.Stat(filepath.Join(repo, StoryDir, st.ID+".yml")); err == nil {
		t.Fatal("story file left behind")
	}
	if t2, _ := s.Task(a.ID); t2.PlanPath != got.PlanPath || t2.Plan == "" {
		t.Fatalf("plan unlinked: %+v", t2)
	}
}

// A board JSON export with stories round-trips; one from before stories imports.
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
	split := b
	split.Tasks = append([]Task(nil), b.Tasks...)
	split.Tasks = append(split.Tasks, Task{ID: "KB-90", Title: "kid", Column: b.Tasks[0].Column, Parent: a.ID})
	if err := s.Import("me", split); err == nil || !strings.Contains(err.Error(), "parent") {
		t.Fatalf("sub-task outside its parent's story imported: %v", err)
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
	if got, _ := s.Task(a.ID); got.Story != "" || got.Plan != "# p" {
		t.Fatalf("import from before stories: %+v", got)
	}
}

// setFront changes only its key's line and leaves the rest of the front matter as written.
func TestSetFront(t *testing.T) {
	for _, c := range []struct{ in, key, val, want string }{
		{"# p\n", "story", "KB-1", "---\nstory: KB-1\n---\n# p\n"},
		{"# p\n", "story", "", "# p\n"},
		{"---\nstatus: awaiting\n\nowner: me\n---\n# p\n", "story", "KB-1", "---\nstatus: awaiting\n\nowner: me\nstory: KB-1\n---\n# p\n"},
		{"---\nstory: KB-9\nstatus: awaiting\n---\n# p\n", "story", "KB-1", "---\nstory: KB-1\nstatus: awaiting\n---\n# p\n"},
		{"---\nstatus: awaiting\n\nstory: KB-9\nowner: me\n---\n# p\n", "story", "", "---\nstatus: awaiting\n\nowner: me\n---\n# p\n"},
		{"---\nstory: KB-9\n---\n# p\n", "story", "", "# p\n"},
	} {
		if got := setFront(c.in, c.key, c.val); got != c.want {
			t.Errorf("setFront(%q, %s=%q) = %q, want %q", c.in, c.key, c.val, got, c.want)
		}
	}
}

// Renaming or removing a label reaches stories too, so their labels stay valid.
func TestStoryLabels(t *testing.T) {
	d := openTest(t, filepath.Join(t.TempDir(), "k.db"), nil)
	p, _ := d.AddProject("L", "")
	s, _ := d.Project(p.ID)
	st, err := s.CreateStory("me", "ui", StoryInput{Title: "s", Labels: []string{"feature", "bug"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RenameLabel("me", RenameInput{From: "feature", To: "epic"}); err != nil {
		t.Fatal(err)
	}
	b, _ := s.Board()
	var keep []Label
	for _, l := range b.Labels {
		if l.Name != "bug" {
			keep = append(keep, l)
		}
	}
	if err := s.SaveLabels("me", keep); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Story(st.ID)
	if !slices.Equal(got.Labels, []string{"epic"}) {
		t.Fatalf("story labels: %v", got.Labels)
	}
	labels := []string{"epic"}
	if _, err := s.UpdateStory("me", "ui", StoryPatch{ID: st.ID, Labels: &labels}); err != nil {
		t.Fatalf("update with the renamed label: %v", err)
	}
}

// Superseded plans are not counted: a re-planned task can still reach "all plans implemented".
func TestStoryRollupSuperseded(t *testing.T) {
	r := StoryRollup([]Task{{PlanStatus: "implemented"}, {PlanStatus: "superseded"}, {PlanStatus: "awaiting"}, {}}, nil)
	if r.Tasks != 4 || r.Plans != 2 || r.PlansImplemented != 1 || r.PlansAwaiting != 1 {
		t.Fatalf("rollup: %+v", r)
	}
}

// Deleting all tasks leaves the stories, with their comments.
func TestDeleteAllTasksKeepsStoryComments(t *testing.T) {
	d := openTest(t, filepath.Join(t.TempDir(), "k.db"), nil)
	p, _ := d.AddProject("Wipe", "")
	s, _ := d.Project(p.ID)
	a, _ := s.CreateTask("me", "ui", TaskInput{Title: "A"})
	st := inStory(t, s, a.ID)
	for _, id := range []string{a.ID, st.ID} {
		if _, err := s.AddComment("me", "ui", CommentInput{ID: id, Text: "hi"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteAllTasks("me"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Story(st.ID); err != nil || len(got.Comments) != 1 {
		t.Fatalf("story after the delete: %+v %v", got, err)
	}
	var n int
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM comments WHERE project=?`, p.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("comments left: %d %v", n, err)
	}
}

// A linked document's own story: line stays while its task has no story; a line the board wrote goes, also after
// the project's id prefix changed.
func TestLinkedDocOwnStory(t *testing.T) {
	d := openTest(t, filepath.Join(t.TempDir(), "k.db"), nil)
	repo := t.TempDir()
	p, _ := d.AddProject("Own", repo)
	s, _ := d.Project(p.ID)
	a, _ := s.CreateTask("me", "ui", TaskInput{Title: "A"})
	doc := filepath.Join(repo, "spec.md")
	if err := os.WriteFile(doc, []byte("---\nstory: JIRA-12\n---\n# Spec\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetPlan("me", "ui", PlanInput{ID: a.ID, Path: "spec.md"}); err != nil {
		t.Fatal(err)
	}
	if f := readFile(t, doc); !strings.Contains(f, "story: JIRA-12") {
		t.Fatalf("own story line lost on link:\n%s", f)
	}
	body := "# Spec v2"
	if _, err := s.SetPlan("me", "ui", PlanInput{ID: a.ID, Body: &body}); err != nil {
		t.Fatal(err)
	}
	if f := readFile(t, doc); !strings.Contains(f, "story: JIRA-12") || !strings.Contains(f, body) {
		t.Fatalf("own story line lost on edit:\n%s", f)
	}
	st := inStory(t, s, a.ID)
	if f := readFile(t, doc); !strings.Contains(f, "story: "+st.ID) {
		t.Fatalf("board story not written:\n%s", f)
	}
	set, _ := getSettings(s.db, s.pid)
	set.Prefix = "NEW"
	if err := s.SaveSettings("me", set); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteStory("me", "ui", st.ID); err != nil {
		t.Fatal(err)
	}
	if f := readFile(t, doc); strings.Contains(f, "story:") {
		t.Fatalf("deleted story still named:\n%s", f)
	}

	// an imported board keeps its prefix as it is, dash included
	b, err := s.Board()
	if err != nil {
		t.Fatal(err)
	}
	b.Settings.Prefix = "MY-APP"
	if err := s.Import("me", b); err != nil {
		t.Fatal(err)
	}
	st = inStory(t, s, a.ID)
	if f := readFile(t, doc); !strings.HasPrefix(st.ID, "MY-APPS-") || !strings.Contains(f, "story: "+st.ID) {
		t.Fatalf("story %s not written:\n%s", st.ID, f)
	}
	if err := s.DeleteStory("me", "ui", st.ID); err != nil {
		t.Fatal(err)
	}
	if f := readFile(t, doc); strings.Contains(f, "story:") {
		t.Fatalf("deleted story with a dashed prefix still named:\n%s", f)
	}
}

// Plan files made when Project files is switched on are named in the story file straight away.
func TestStoryFileNamesBackfilledPlan(t *testing.T) {
	d := openTest(t, filepath.Join(t.TempDir(), "k.db"), nil)
	repo := t.TempDir()
	p, _ := d.AddProject("Late", repo)
	s, _ := d.Project(p.ID)
	set, _ := getSettings(s.db, s.pid)
	set.Storage = ""
	if err := s.SaveSettings("me", set); err != nil {
		t.Fatal(err)
	}
	a, _ := s.CreateTask("me", "ui", TaskInput{Title: "A"})
	st := inStory(t, s, a.ID)
	body := "# A"
	if _, err := s.SetPlan("me", "ui", PlanInput{ID: a.ID, Body: &body}); err != nil {
		t.Fatal(err)
	}
	set.Storage = StorageFiles
	if err := s.SaveSettings("me", set); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Task(a.ID)
	if f := readFile(t, filepath.Join(repo, StoryDir, st.ID+".yml")); got.PlanPath == "" || !strings.Contains(f, "plan_file: "+got.PlanPath) {
		t.Fatalf("plan %q missing from the story file:\n%s", got.PlanPath, f)
	}
}

// Search finds stories by their text and labels; filters on fields only tasks have leave them out.
func TestSearchStories(t *testing.T) {
	d := openTest(t, filepath.Join(t.TempDir(), "k.db"), nil)
	p, _ := d.AddProject("S", "")
	s, _ := d.Project(p.ID)
	st, err := s.CreateStory("me", "ui", StoryInput{Title: "Checkout flow", Description: "pay by card", Labels: []string{"feature"}})
	if err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]int{"checkout": 1, "card": 1, st.ID: 1, "label:feature": 1, "": 0, "is:open checkout": 0, "@me checkout": 0} {
		if hits, err := d.Search(q, 10); err != nil || len(hits) != want || want == 1 && (hits[0].ID != st.ID || !hits[0].Story) {
			t.Errorf("Search(%q) = %+v %v, want %d", q, hits, err, want)
		}
	}
}
