package store

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestStateRoundTrip: export → import into a fresh database → export again gives identical documents,
// ids, comments, events, positions and the task counter included.
func TestStateRoundTrip(t *testing.T) {
	a := openTest(t, filepath.Join(t.TempDir(), "a.db"), nil)
	p, _ := a.AddProject("Round", "")
	s, _ := a.Project(p.ID)
	t1, err := s.CreateTask("me", "ui", TaskInput{Title: "one", Labels: []string{"bug"}, Checklist: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := s.AddComment("me", "ui", CommentInput{ID: t1.ID, Text: "hi"})
	s.AddComment("claude", "mcp", CommentInput{ID: t1.ID, Text: "reply", ReplyTo: c.ID})
	plan := "# Plan\n\nstep"
	inStory(t, s, t1.ID)
	if _, err := s.SetPlan("claude", "mcp", PlanInput{ID: t1.ID, Body: &plan}); err != nil {
		t.Fatal(err)
	}

	docs, err := a.ExportState()
	if err != nil {
		t.Fatal(err)
	}
	b := openTest(t, filepath.Join(t.TempDir(), "b.db"), nil)
	if err := b.ImportState(docs); err != nil {
		t.Fatal(err)
	}
	again, err := b.ExportState()
	if err != nil {
		t.Fatal(err)
	}
	want, _ := MarshalState(docs)
	got, _ := MarshalState(again)
	if !bytes.Equal(got, want) {
		t.Fatalf("round trip differs\n got %s\nwant %s", got, want)
	}
	// and the decoded form imports too (numbers come back as json.Number)
	var decoded []State
	if err := UnmarshalState(want, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := b.ImportState(decoded); err != nil {
		t.Fatal(err)
	}
	sb, _ := b.Project(p.ID)
	if n, _ := sb.CreateTask("me", "ui", TaskInput{Title: "two"}); n.ID != "KB-3" { // KB-2 is the story
		t.Fatalf("task counter not carried over: new task is %s", n.ID)
	}
}

// TestObjectAdapter: two processes on one file:// bucket. A writes; B is read-only, sees A's change on
// pull and can't write; when A closes, B takes the lock and can write.
func TestObjectAdapter(t *testing.T) {
	dir := t.TempDir()
	// stray files a share picks up must not stop sync: a Finder ._ file, a nested folder, a broken copy
	for _, f := range []string{"projects/._x.json", "projects/old/y.json", "projects/x copy.json"} {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o700)
		os.WriteFile(filepath.Join(dir, f), []byte("not json"), 0o600)
	}
	testObjectAdapter(t, "file://"+dir)
}

// TestObjectAdapterS3Live runs the same against a real S3 server (see internal/objstore TestS3Live for RustFS).
func TestObjectAdapterS3Live(t *testing.T) {
	raw := os.Getenv("AGENT_KANBAN_S3_LIVE")
	if raw == "" {
		t.Skip("set AGENT_KANBAN_S3_LIVE to an s3:// url")
	}
	// a fresh prefix per run: s3://bucket/test?… → s3://bucket/test-<time>?…
	testObjectAdapter(t, strings.Replace(raw, "?", "-"+time.Now().Format("150405.000")+"?", 1))
}

func testObjectAdapter(t *testing.T, url string) {
	sc := &SyncConfig{URL: url, Interval: time.Second}
	a := openTest(t, filepath.Join(t.TempDir(), "k.db"), sc)
	pa, err := a.AddProject("Shared", "")
	if err != nil {
		t.Fatal(err)
	}
	sa, _ := a.Project(pa.ID)
	if _, err := sa.CreateTask("me", "ui", TaskInput{Title: "from A"}); err != nil {
		t.Fatal(err)
	}
	syncNow(t, a)

	b := openTest(t, filepath.Join(t.TempDir(), "k.db"), sc)
	sb, err := b.Project(pa.ID)
	if err != nil {
		t.Fatal("B didn't get A's project:", err)
	}
	if ts, _ := sb.Tasks(); len(ts) != 1 || ts[0].Title != "from A" {
		t.Fatalf("B tasks = %+v", ts)
	}
	if _, err := sb.CreateTask("me", "ui", TaskInput{Title: "from B"}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("B write should be refused, got %v", err)
	}
	if st := b.syncStatus(); st == nil || st.ReadOnly == "" {
		t.Fatalf("B status should say read-only: %+v", st)
	}

	sa.CreateTask("me", "ui", TaskInput{Title: "second from A"})
	syncNow(t, a)
	syncNow(t, b)
	if ts, _ := sb.Tasks(); len(ts) != 2 {
		t.Fatalf("B didn't pull A's second task: %+v", ts)
	}

	a.Close() // releases the lock
	syncNow(t, b)
	if _, err := sb.CreateTask("me", "ui", TaskInput{Title: "from B"}); err != nil {
		t.Fatal("B should hold the lock after A closed:", err)
	}
	syncNow(t, b)
}

func syncNow(t *testing.T, d *DB) {
	t.Helper()
	d.syncOnce(context.Background())
	if st := d.syncStatus(); st != nil && st.Error != "" {
		t.Fatal("sync:", st.Error)
	}
}

func openTest(t *testing.T, path string, sc *SyncConfig) *DB {
	t.Helper()
	d, err := Open(path, "me", sc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// TestObjectAdapterBucketIsTheState: a write is in the bucket when it returns, nothing is kept on this
// machine's disk, a crashed server comes back with every write, and a write the bucket refuses fails
// without staying in memory.
func TestObjectAdapterBucketIsTheState(t *testing.T) {
	bucket, home := t.TempDir(), t.TempDir()
	sc := &SyncConfig{URL: "file://" + bucket + "/", Interval: time.Second} // trailing slash on purpose
	path := filepath.Join(home, "k.db")
	a, err := Open(path, "me", sc)
	if err != nil {
		t.Fatal(err)
	}
	p, err := a.AddProject("P", "")
	if err != nil {
		t.Fatal(err)
	}
	sa, _ := a.Project(p.ID)
	if _, err := sa.CreateTask("me", "ui", TaskInput{Title: "acked"}); err != nil {
		t.Fatal(err)
	}
	doc := filepath.Join(bucket, "projects", p.ID+".json")
	if data, _ := os.ReadFile(doc); !bytes.Contains(data, []byte("acked")) { // no sync round ran
		t.Fatal("the write returned before it was in the bucket")
	}
	if left, _ := os.ReadDir(home); len(left) != 0 {
		t.Fatalf("the adapter left files on this machine: %v", left)
	}

	// crash: memory is gone and the lease is left behind
	a.db.Close()
	os.Remove(filepath.Join(bucket, "lock.json"))
	a = openTest(t, path, sc)
	sa, err = a.Project(p.ID)
	if err != nil {
		t.Fatal("restart lost the project:", err)
	}
	if got := taskTitles(t, sa); got != "acked" {
		t.Fatalf("after restart tasks = %q", got)
	}

	if os.Geteuid() == 0 {
		return // root writes into a read-only folder
	}
	os.Chmod(filepath.Join(bucket, "projects"), 0o500)
	_, err = sa.CreateTask("me", "ui", TaskInput{Title: "refused"})
	os.Chmod(filepath.Join(bucket, "projects"), 0o700)
	if err == nil {
		t.Fatal("a write the bucket refused was acknowledged")
	}
	if got := taskTitles(t, sa); got != "acked" {
		t.Fatalf("the refused write stayed in memory: %q", got)
	}
	if _, err := sa.CreateTask("me", "ui", TaskInput{Title: "after"}); err != nil {
		t.Fatal("writes should work again once storage does:", err)
	}
	if data, _ := os.ReadFile(doc); !bytes.Contains(data, []byte("after")) || bytes.Contains(data, []byte("refused")) {
		t.Fatalf("bucket after the refused write: %s", data)
	}
}

// TestObjectAdapterStaleWriter: A stalls past its lease without noticing, and B takes over and writes.
// A's next write must fail instead of replacing B's document, and A then follows B read-only.
func TestObjectAdapterStaleWriter(t *testing.T) {
	bucket := t.TempDir()
	sc := &SyncConfig{URL: "file://" + bucket, Interval: time.Second}
	a := openTest(t, filepath.Join(t.TempDir(), "k.db"), sc)
	p, _ := a.AddProject("P", "")
	sa, _ := a.Project(p.ID)
	if _, err := sa.CreateTask("me", "ui", TaskInput{Title: "from A"}); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(bucket, "lock.json")) // A's lease "expired"; A still believes in it
	b := openTest(t, filepath.Join(t.TempDir(), "k.db"), sc)
	sb, _ := b.Project(p.ID)
	if _, err := sb.CreateTask("me", "ui", TaskInput{Title: "from B"}); err != nil {
		t.Fatal(err)
	}

	if _, err := sa.CreateTask("me", "ui", TaskInput{Title: "stale"}); err == nil {
		t.Fatal("the stale writer's write was acknowledged")
	}
	data, _ := os.ReadFile(filepath.Join(bucket, "projects", p.ID+".json"))
	if !bytes.Contains(data, []byte("from B")) || bytes.Contains(data, []byte("stale")) {
		t.Fatalf("the stale writer changed B's document: %s", data)
	}
	syncNow(t, a)
	if got := taskTitles(t, sa); got != "from A,from B" {
		t.Fatalf("A should follow the bucket, has %q", got)
	}
	if _, err := sa.CreateTask("me", "ui", TaskInput{Title: "again"}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("A should be read-only now, got %v", err)
	}
}

// TestObjectAdapterNewerBoard: a board with a column this agent-kanban doesn't know (a newer one wrote it)
// opens read-only and leaves the lock alone, so the column is never stripped from the bucket.
func TestObjectAdapterNewerBoard(t *testing.T) {
	bucket := t.TempDir()
	sc := &SyncConfig{URL: "file://" + bucket, Interval: time.Second}
	a, err := Open(filepath.Join(t.TempDir(), "k.db"), "me", sc)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := a.AddProject("P", "")
	sa, _ := a.Project(p.ID)
	sa.CreateTask("me", "ui", TaskInput{Title: "one"})
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	doc := filepath.Join(bucket, "projects", p.ID+".json")
	data, _ := os.ReadFile(doc)
	var s State
	if err := UnmarshalState(data, &s); err != nil {
		t.Fatal(err)
	}
	for _, r := range s.Rows["tasks"] {
		r["future"] = "kept"
	}
	data, _ = MarshalState(s)
	os.WriteFile(doc, data, 0o600)

	b := openTest(t, filepath.Join(t.TempDir(), "k.db"), sc)
	sb, err := b.Project(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := taskTitles(t, sb); got != "one" {
		t.Fatalf("the board should still be readable, tasks = %q", got)
	}
	_, err = sb.CreateTask("me", "ui", TaskInput{Title: "two"})
	if !errors.Is(err, ErrReadOnly) || !strings.Contains(err.Error(), "tasks.future") {
		t.Fatalf("want read-only naming tasks.future, got %v", err)
	}
	syncNow(t, b)
	syncNow(t, b)
	if _, err := os.Stat(filepath.Join(bucket, "lock.json")); err == nil {
		t.Fatal("a server that can't write the board kept its lock")
	}
	if data, _ := os.ReadFile(doc); !bytes.Contains(data, []byte(`"future"`)) {
		t.Fatal("the unknown column was stripped from the bucket")
	}
}

// taskTitles is the board's task titles in id order, comma separated.
func taskTitles(t *testing.T, s *Store) string {
	t.Helper()
	ts, err := s.Tasks()
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(ts, func(a, b Task) int { return cmp.Compare(a.Created, b.Created) })
	titles := []string{}
	for _, x := range ts {
		titles = append(titles, x.Title)
	}
	return strings.Join(titles, ",")
}

// TestImportMerges: a second machine's board imported into a shared one keeps the target's members and
// comments; clashing comment ids move past the target's, with reply_to following.
func TestImportMerges(t *testing.T) {
	board := func(name, member string) *DB {
		d := openTest(t, filepath.Join(t.TempDir(), name+".db"), nil)
		p, _ := d.AddProject(name, "")
		s, _ := d.Project(p.ID)
		tk, _ := s.CreateTask(member, "ui", TaskInput{Title: name})
		c, _ := s.AddComment(member, "ui", CommentInput{ID: tk.ID, Text: "first"})
		if _, err := s.AddComment(member, "ui", CommentInput{ID: tk.ID, Text: "reply", ReplyTo: c.ID}); err != nil {
			t.Fatal(err)
		}
		if err := d.ensureMembers(member); err != nil {
			t.Fatal(err)
		}
		return d
	}
	alice, bob := board("alice", "alice"), board("bob", "bob")
	docs, err := bob.ExportState()
	if err != nil {
		t.Fatal(err)
	}
	if err := alice.ImportState(docs); err != nil {
		t.Fatal(err)
	}
	ids, _ := dumpRows(alice.db, `SELECT id, reply_to FROM comments ORDER BY id`)
	if len(ids) != 4 || ids[2]["id"] != int64(3) || ids[3]["reply_to"] != int64(3) {
		t.Fatalf("comments after merge: %v", ids)
	}
	names, _ := dumpRows(alice.db, `SELECT name FROM members WHERE name IN ('alice','bob')`)
	if len(names) != 2 {
		t.Fatalf("members after merge: %v", names)
	}
}

// state export opens a bucket read-only: its in-memory engine still needs the tables to load into.
func TestOpenSourceObjectStore(t *testing.T) {
	bucket, home := t.TempDir(), t.TempDir()
	sc := &SyncConfig{URL: "file://" + bucket, Interval: time.Second}
	a := openTest(t, filepath.Join(home, "k.db"), sc)
	p, err := a.AddProject("P", "")
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	r, err := OpenSource(filepath.Join(home, "k.db"), "me", sc)
	if err != nil {
		t.Fatal(err)
	}
	defer r.db.Close()
	st, err := r.ExportState()
	if err != nil || !slices.ContainsFunc(st, func(s State) bool { return s.Project == p.ID }) {
		t.Fatalf("export: %v %+v", err, st)
	}
}
