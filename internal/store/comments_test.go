package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Passage comments on a plan: anchor stored and normalised, one level of replies, only the board resolves.
func TestPlanComments(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "k.db"), "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, _ := db.AddProject("C", "")
	s, _ := db.Project(p.ID)
	a, _ := s.CreateTask("me", "ui", TaskInput{Title: "A"})
	inStory(t, s, a.ID)
	anchor := &Anchor{Quote: "  atomic   write:\n temp file ", Prefix: strings.Repeat("x", 100) + " before", Suffix: "after " + strings.Repeat("y", 100), Section: "Proposed approach", PlanVersion: 99}

	if _, err := s.AddComment("me", "ui", CommentInput{ID: a.ID, Text: "why?", Anchor: anchor}); err == nil {
		t.Fatal("anchored comment on a task without a plan")
	}
	body := "# A\n\natomic write: temp file, rename"
	s.SetPlan("bot", "mcp", PlanInput{ID: a.ID, Body: &body})
	c, err := s.AddComment("me", "ui", CommentInput{ID: a.ID, Text: "Windows rename?", Anchor: anchor})
	if err != nil {
		t.Fatal(err)
	}
	if c.Quote != "atomic write: temp file" || len(c.Prefix) != 64 || !strings.HasSuffix(c.Prefix, " before") || len(c.Suffix) != 64 || c.PlanVersion != 1 || c.Section != "Proposed approach" {
		t.Fatalf("anchor: %+v", c.Anchor)
	}
	if _, err := s.AddComment("me", "ui", CommentInput{ID: a.ID, Text: "x", Anchor: &Anchor{Quote: strings.Repeat("q", 501)}}); err == nil {
		t.Fatal("over-long quote accepted")
	}

	// a reply to a reply joins the thread; a reply to another task's comment is refused
	r1, err := s.AddComment("bot", "mcp", CommentInput{ID: a.ID, Text: "changed in v2", ReplyTo: c.ID})
	if err != nil || r1.ReplyTo != c.ID {
		t.Fatalf("reply: %+v %v", r1, err)
	}
	if r2, _ := s.AddComment("me", "ui", CommentInput{ID: a.ID, Text: "thanks", ReplyTo: r1.ID}); r2.ReplyTo != c.ID {
		t.Fatalf("nested reply not flattened: %+v", r2)
	}
	b, _ := s.CreateTask("me", "ui", TaskInput{Title: "B"})
	if _, err := s.AddComment("me", "ui", CommentInput{ID: b.ID, Text: "x", ReplyTo: c.ID}); err == nil {
		t.Fatal("reply across tasks accepted")
	}

	// only the board resolves, and only top-level comments
	if err := s.ResolveComment("bot", "mcp", a.ID, c.ID, true); err == nil {
		t.Fatal("agent resolved a comment")
	}
	if err := s.ResolveComment("me", "ui", a.ID, r1.ID, true); err == nil {
		t.Fatal("resolved a reply")
	}
	if err := s.ResolveComment("me", "ui", a.ID, c.ID, true); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Task(a.ID)
	if len(got.Comments) != 3 || !got.Comments[0].Resolved || got.Comments[0].Quote == "" {
		t.Fatalf("stored: %+v", got.Comments)
	}

	// deleting: agents can't; a thread goes with its replies; a single reply goes alone
	if err := s.DeleteComment("bot", "mcp", a.ID, c.ID); err == nil {
		t.Fatal("agent deleted a comment")
	}
	defer func() {
		extra, _ := s.AddComment("me", "ui", CommentInput{ID: a.ID, Text: "tmp", Anchor: &Anchor{Quote: "temp file"}})
		r, _ := s.AddComment("me", "ui", CommentInput{ID: a.ID, Text: "r", ReplyTo: extra.ID})
		if err := s.DeleteComment("me", "ui", a.ID, r.ID); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.Task(a.ID); len(got.Comments) != 4 {
			t.Fatalf("reply delete: %d comments", len(got.Comments))
		}
		if err := s.DeleteComment("me", "ui", a.ID, c.ID); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.Task(a.ID); len(got.Comments) != 1 || got.Comments[0].ID != extra.ID {
			t.Fatalf("thread delete should take its replies: %+v", got.Comments)
		}
		if err := s.DeleteComment("me", "ui", b.ID, extra.ID); err == nil {
			t.Fatal("deleted a comment through another task")
		}
	}()

	// export / import keeps anchors and re-links replies to the new ids
	full, _ := s.Board()
	p2, _ := db.AddProject("C2", "")
	s2, _ := db.Project(p2.ID)
	if err := s2.Import("me", full); err != nil {
		t.Fatal(err)
	}
	t2, _ := s2.Task(a.ID)
	if len(t2.Comments) != 3 || t2.Comments[1].ReplyTo != t2.Comments[0].ID || t2.Comments[0].Quote != c.Quote || !t2.Comments[0].Resolved {
		t.Fatalf("import: %+v", t2.Comments)
	}
}

// A database from before passage comments: old comments survive and read as plain ones.
func TestMigrateCommentAnchor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	raw, err := sql.Open("turso", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE comments (id INTEGER PRIMARY KEY, project TEXT NOT NULL, task_id TEXT NOT NULL, who TEXT NOT NULL, text TEXT NOT NULL, t INTEGER NOT NULL)`,
		`INSERT INTO comments(project,task_id,who,text,t) VALUES ('p','KB-1','me','old one',1)`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	raw.Close()
	db, err := Open(path, "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var who, quote string
	var reply, resolved int
	if err := db.db.QueryRow(`SELECT who,quote,reply_to,resolved FROM comments WHERE text='old one'`).Scan(&who, &quote, &reply, &resolved); err != nil || who != "me" || quote != "" || reply != 0 || resolved != 0 {
		t.Fatalf("old comment after upgrade: %q %q %d %d %v", who, quote, reply, resolved, err)
	}
}

// Stories take the same comments as tasks: plain ones, passages of the description, threads, resolve and delete,
// on the board, in the story file and through an export; deleting the story takes them with it.
func TestStoryComments(t *testing.T) {
	d := openTest(t, filepath.Join(t.TempDir(), "k.db"), nil)
	repo := t.TempDir()
	p, _ := d.AddProject("SC", repo)
	s, _ := d.Project(p.ID)
	a, _ := s.CreateTask("me", "ui", TaskInput{Title: "A"})
	st, _ := s.CreateStory("me", "ui", StoryInput{Title: "Search"})

	plain, err := s.AddComment("claude", "mcp", CommentInput{ID: st.ID, Text: "scope?"})
	if err != nil {
		t.Fatal(err)
	}
	if ev, _ := s.Events(1); ev[0].Action != "commented on" || ev[0].TaskID != st.ID {
		t.Fatalf("event: %+v", ev[0])
	}
	if _, err := s.AddComment("me", "ui", CommentInput{ID: st.ID, Text: "x", Anchor: &Anchor{Quote: "goal"}}); err == nil || !strings.Contains(err.Error(), "no description") {
		t.Fatalf("passage comment on an empty description: %v", err)
	}
	if _, err := s.UpdateStory("me", "ui", StoryPatch{ID: st.ID, Description: ptrS("## Goal\nfind things fast")}); err != nil {
		t.Fatal(err)
	}
	c, err := s.AddComment("me", "ui", CommentInput{ID: st.ID, Text: "how fast?", Anchor: &Anchor{Quote: " things  fast", Section: "Goal", PlanVersion: 7}})
	if err != nil || c.Quote != "things fast" || c.PlanVersion != 0 || c.Section != "Goal" {
		t.Fatalf("passage comment: %+v %v", c, err)
	}
	r, err := s.AddComment("claude", "mcp", CommentInput{ID: st.ID, Text: "under 100 ms", ReplyTo: c.ID})
	if err != nil || r.ReplyTo != c.ID {
		t.Fatalf("reply: %+v %v", r, err)
	}
	if _, err := s.AddComment("me", "ui", CommentInput{ID: a.ID, Text: "x", ReplyTo: c.ID}); err == nil {
		t.Fatal("replied on a task to a story's comment")
	}
	if err := s.ResolveComment("claude", "mcp", st.ID, c.ID, true); err == nil {
		t.Fatal("agent resolved a comment")
	}
	if err := s.ResolveComment("me", "ui", st.ID, c.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteComment("me", "ui", a.ID, plain.ID); err == nil {
		t.Fatal("deleted a story's comment through a task")
	}
	if _, err := s.AddComment("me", "ui", CommentInput{ID: "KB-99", Text: "x"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown item: %v", err)
	}

	got, _ := s.Story(st.ID)
	if len(got.Comments) != 3 || !got.Comments[1].Resolved || got.Updated < c.T {
		t.Fatalf("story: %+v", got)
	}
	if ta, _ := s.Task(a.ID); len(ta.Comments) != 0 {
		t.Fatalf("task got the story's comments: %+v", ta.Comments)
	}
	b, _ := s.Board()
	if len(b.Stories) != 1 || len(b.Stories[0].Comments) != 3 || len(b.Tasks[0].Comments) != 0 {
		t.Fatalf("board: %+v", b.Stories)
	}
	f, err := ParseTicket([]byte(readFile(t, filepath.Join(repo, StoryDir, st.ID+".yml"))))
	if err != nil || len(f.Comments) != 3 || f.Comments[1].Quote != "things fast" || f.Comments[2].ReplyTo != c.ID {
		t.Fatalf("story file: %+v %v", f.Comments, err)
	}

	// an export keeps them, replies re-linked to the new ids
	p2, _ := d.AddProject("SC2", "")
	s2, _ := d.Project(p2.ID)
	if err := s2.Import("me", b); err != nil {
		t.Fatal(err)
	}
	st2, _ := s2.Story(st.ID)
	if len(st2.Comments) != 3 || st2.Comments[2].ReplyTo != st2.Comments[1].ID || st2.Comments[1].Quote != "things fast" {
		t.Fatalf("import: %+v", st2.Comments)
	}

	if err := s.DeleteStory("me", "ui", st.ID, nil); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CommentCounts(); n[st.ID] != 0 {
		t.Fatal("story comments survived its delete")
	}
	if ev, _ := s.Events(1); !strings.Contains(ev[0].Detail, "3 comment(s) deleted") {
		t.Fatalf("delete event: %+v", ev[0])
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
