package store

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// waitFor sets the tasks id waits for.
func waitFor(s *Store, id string, on ...string) error {
	_, err := s.UpdateTask("bot", "mcp", TaskPatch{ID: id, BlockedBy: &on})
	return err
}

func mustWait(t *testing.T, s *Store, id string, on ...string) {
	t.Helper()
	if err := waitFor(s, id, on...); err != nil {
		t.Fatal(err)
	}
}

func refused(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("got %v, want an error with %q", err, want)
	}
}

// blockersOf is the ids OpenBlockers gives for task id.
func blockersOf(t *testing.T, s *Store, id string) string {
	t.Helper()
	b, err := s.Board()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, o := range OpenBlockers(b.Columns, b.Tasks)[id] {
		ids = append(ids, o.ID)
	}
	return strings.Join(ids, " ")
}

func subTask(t *testing.T, s *Store, parent string) string {
	t.Helper()
	k, err := s.CreateTask("bot", "mcp", TaskInput{Title: "sub", Parent: parent})
	if err != nil {
		t.Fatal(err)
	}
	return k.ID
}

func TestBlockers(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { blockers(t, openTest(t, filepath.Join(t.TempDir(), "k.db"), nil)) })
	t.Run("postgres", func(t *testing.T) { blockers(t, openTest(t, "", pgTestConfig(t))) })
}

func blockers(t *testing.T, db *DB) {
	s := planBoard(t, db, "", 4)
	k, err := s.CreateTask("bot", "mcp", TaskInput{Title: "k", BlockedBy: []string{" KB-2 ", "KB-1", "", "KB-2"}})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Task(k.ID); !slices.Equal(got.BlockedBy, []string{"KB-2", "KB-1"}) || !slices.Equal(k.BlockedBy, got.BlockedBy) {
		t.Fatalf("stored %q, returned %q", got.BlockedBy, k.BlockedBy)
	}
	mustWait(t, s, k.ID, "KB-1", "KB-3")
	if ev, _ := s.Events(1); ev[0].Detail != "blocked by KB-2, KB-1 → KB-1, KB-3" {
		t.Errorf("activity: %q", ev[0].Detail)
	}

	// a sub-task waits for its parent's blockers too; review doesn't unblock, done and closed do
	sub := subTask(t, s, k.ID)
	mustWait(t, s, sub, "KB-4", "KB-3")
	for _, step := range []struct{ id, col, k, sub string }{
		{"KB-4", "review", "KB-1 KB-3", "KB-4 KB-3 KB-1"},
		{"KB-4", "done", "KB-1 KB-3", "KB-3 KB-1"},
		{"KB-3", "closed", "KB-1", "KB-1"},
		{"KB-1", "done", "", ""},
		{"KB-1", "todo", "KB-1", "KB-1"},
	} {
		if _, err := s.MoveTask("me", "ui", MoveInput{ID: step.id, Column: step.col}); err != nil {
			t.Fatal(err)
		}
		if a, b := blockersOf(t, s, k.ID), blockersOf(t, s, sub); a != step.k || b != step.sub {
			t.Errorf("%s in %s: %q and %q, want %q and %q", step.id, step.col, a, b, step.k, step.sub)
		}
	}
	mustWait(t, s, k.ID)
	if ev, _ := s.Events(1); ev[0].Detail != "blocked by KB-1, KB-3 → nothing" || blockersOf(t, s, k.ID) != "" {
		t.Errorf("an empty list didn't clear: %q", ev[0].Detail)
	}
}

func TestBlockerLoops(t *testing.T) {
	s := stepBoard(t)
	for range 4 {
		if _, err := s.CreateTask("me", "ui", TaskInput{Title: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	sub := subTask(t, s, "KB-1") // KB-5
	parent := func(id, p string) error {
		_, err := s.UpdateTask("bot", "mcp", TaskPatch{ID: id, Parent: &p})
		return err
	}
	refused(t, waitFor(s, "KB-2", "KB-99"), `"KB-99" not found`)
	refused(t, waitFor(s, "KB-2", "KB-2"), "can't wait for itself")
	refused(t, waitFor(s, "KB-1", sub), "KB-1 can't wait for its own sub-task KB-5: that is a loop")
	refused(t, waitFor(s, sub, "KB-1"), "KB-5 can't wait for KB-1: that is a loop (KB-5 → KB-1 → KB-5)")

	mustWait(t, s, "KB-3", "KB-2")
	refused(t, waitFor(s, "KB-2", "KB-3"), "KB-2 can't wait for KB-3: that is a loop (KB-2 → KB-3 → KB-2)")
	s.MoveTask("me", "ui", MoveInput{ID: "KB-3", Column: "done"})
	refused(t, waitFor(s, "KB-2", "KB-3"), "loop") // a finished task can be reopened

	// through a parent: KB-1 waits for its sub-task, which waits for KB-3
	mustWait(t, s, sub, "KB-3")
	refused(t, waitFor(s, "KB-2", "KB-1"), "KB-2 can't wait for KB-1: that is a loop (KB-2 → KB-1 → KB-5 → KB-3 → KB-2)")
	mustWait(t, s, sub)

	// the sub-task gets its parent's link, so the loop is without the parent
	mustWait(t, s, "KB-2", sub)
	refused(t, waitFor(s, "KB-1", "KB-2"), "KB-1 can't wait for KB-2: that is a loop (KB-5 → KB-2 → KB-5)")

	// made by the parent alone, on a change and on a new task
	mustWait(t, s, "KB-2", "KB-1")
	mustWait(t, s, "KB-4", "KB-2")
	refused(t, parent("KB-4", "KB-1"), "KB-4 can't be a sub-task of KB-1: that is a loop (KB-4 → KB-2 → KB-1 → KB-4)")
	_, err := s.CreateTask("bot", "mcp", TaskInput{Title: "n", Parent: "KB-1", BlockedBy: []string{"KB-2"}})
	refused(t, err, "the new task can't wait for KB-2: that is a loop (the new task → KB-2 → KB-1 → the new task)")
	if n, _ := s.Tasks(); len(n) != 5 {
		t.Errorf("a refused task was created: %d tasks", len(n))
	}
}

// Links an older server left on a shared board: a loop doesn't stop or hang other edits and can be undone, and the
// link to a task it deleted doesn't block, or stop the list from being changed.
func TestBlockersOldServer(t *testing.T) {
	s := stepBoard(t)
	for range 4 {
		s.CreateTask("me", "ui", TaskInput{Title: "t"})
	}
	for _, q := range []string{`UPDATE tasks SET blocked_by='["KB-2"]' WHERE id='KB-1'`, `UPDATE tasks SET blocked_by='["KB-1"]' WHERE id='KB-2'`,
		`UPDATE tasks SET blocked_by='["KB-99"]' WHERE id='KB-4'`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if got := blockersOf(t, s, "KB-4"); got != "" {
		t.Errorf("a missing task blocks: %s", got)
	}
	mustWait(t, s, "KB-3", "KB-1") // walks into the loop
	mustWait(t, s, "KB-4", "KB-99", "KB-3")
	if got, _ := s.Task("KB-4"); !slices.Equal(got.BlockedBy, []string{"KB-3"}) {
		t.Errorf("links: %q", got.BlockedBy)
	}
	if _, err := s.UpdateTask("bot", "mcp", TaskPatch{ID: "KB-1", Title: ptr("renamed")}); err != nil {
		t.Error(err)
	}
	mustWait(t, s, "KB-1")
}

func TestDeletedBlockers(t *testing.T) {
	s := stepBoard(t)
	for range 4 {
		s.CreateTask("me", "ui", TaskInput{Title: "t"})
	}
	sub := subTask(t, s, "KB-2")
	mustPlan(t, s, "mcp", PlanInput{ID: "KB-3", Body: ptr("# P")})
	step := subTask(t, s, "KB-3")
	mustWait(t, s, "KB-4", "KB-1", sub, step, "KB-3")
	left := func(after string, want ...string) {
		t.Helper()
		if got, _ := s.Task("KB-4"); !slices.Equal(got.BlockedBy, want) {
			t.Errorf("after deleting %s: %q, want %q", after, got.BlockedBy, want)
		}
	}
	s.DeleteTask("me", "ui", "KB-1")
	left("a blocker", sub, step, "KB-3")
	s.DeleteTask("me", "ui", "KB-2")
	left("a blocker's parent", step, "KB-3")
	mustPlan(t, s, "ui", PlanInput{ID: "KB-3", Body: ptr("")})
	left("the plan a blocker is a step of", "KB-3")
}

func TestBlockersImport(t *testing.T) {
	s := stepBoard(t)
	for range 3 {
		s.CreateTask("me", "ui", TaskInput{Title: "t"})
	}
	sub := subTask(t, s, "KB-1")
	mustWait(t, s, "KB-1", "KB-3", "KB-2")
	want := []string{"KB-3", "KB-2"}
	b, _ := s.Board()
	if err := s.Import("me", b); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Task("KB-1"); !slices.Equal(got.BlockedBy, want) {
		t.Errorf("import: %q", got.BlockedBy)
	}
	docs, err := s.ExportState()
	if err != nil {
		t.Fatal(err)
	}
	other := openTest(t, filepath.Join(t.TempDir(), "o.db"), nil)
	if err := other.ImportState(docs); err != nil {
		t.Fatal(err)
	}
	so, _ := other.Project(s.pid)
	if got, _ := so.Task("KB-1"); !slices.Equal(got.BlockedBy, want) {
		t.Errorf("state import: %q", got.BlockedBy)
	}

	for on, msg := range map[string]string{"KB-99": "not in the import", "KB-2": "itself", sub: "that is a loop"} {
		bad, _ := s.Board()
		for i := range bad.Tasks {
			if bad.Tasks[i].ID == "KB-2" {
				bad.Tasks[i].BlockedBy = []string{on}
			}
		}
		refused(t, s.Import("me", bad), msg)
	}
	if got, _ := s.Task("KB-1"); !slices.Equal(got.BlockedBy, want) {
		t.Errorf("a refused import changed the board: %q", got.BlockedBy)
	}
}

func TestBlockersInTicketFile(t *testing.T) {
	repo := t.TempDir()
	s := planBoard(t, openTest(t, filepath.Join(t.TempDir(), "k.db"), nil), repo, 2)
	mustWait(t, s, "KB-2", "KB-1")
	b, _ := os.ReadFile(filepath.Join(repo, TicketDir, "KB-2.yml"))
	if !strings.Contains(string(b), "\nblocked_by: [KB-1]\n") {
		t.Errorf("KB-2.yml:\n%s", b)
	}
}

// A board from before blocked_by gets the column, its tasks without links.
func TestMigrateBlockedBy(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { migrateBlockedBy(t, filepath.Join(t.TempDir(), "k.db"), nil) })
	t.Run("postgres", func(t *testing.T) { migrateBlockedBy(t, "", pgTestConfig(t)) })
}

func migrateBlockedBy(t *testing.T, path string, sc *SyncConfig) {
	db, err := Open(path, "me", sc)
	if err != nil {
		t.Fatal(err)
	}
	s := planBoard(t, db, "", 2)
	if _, err := db.db.Exec(`ALTER TABLE tasks DROP COLUMN blocked_by`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, _ = openTest(t, path, sc).Project(s.pid)
	if got, err := s.Task("KB-2"); err != nil || len(got.BlockedBy) != 0 {
		t.Fatalf("after the upgrade: %q %v", got.BlockedBy, err)
	}
	mustWait(t, s, "KB-2", "KB-1")
}

// A version 2 document in a bucket (v0.5.0) loads and stays writable; the next write makes it this version.
func TestBlockersBucketUpgrade(t *testing.T) {
	bucket := t.TempDir()
	sc := &SyncConfig{URL: "file://" + bucket, Interval: time.Second}
	db, err := Open("", "me", sc)
	if err != nil {
		t.Fatal(err)
	}
	s := planBoard(t, db, "", 2)
	docs, err := db.ExportState()
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	old := docs[1]
	old.Version = 2
	for _, r := range old.Rows["tasks"] {
		delete(r, "blocked_by")
	}
	data, _ := MarshalState(old)
	file := filepath.Join(bucket, "projects", s.pid+".json")
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	s, _ = openTest(t, "", sc).Project(s.pid)
	mustWait(t, s, "KB-2", "KB-1")
	if b, _ := os.ReadFile(file); !strings.Contains(string(b), `"version": 3`) {
		t.Error("the document kept its old version")
	}
}
