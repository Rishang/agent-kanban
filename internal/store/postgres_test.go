package store

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// TestPostgresLive runs against a real Postgres (or Supabase), each run in a fresh schema:
//
//	docker run -d -p 55432:5432 -e POSTGRES_PASSWORD=pg postgres:18-alpine
//	AGENT_KANBAN_PG_LIVE='postgres://postgres:pg@127.0.0.1:55432/postgres?sslmode=disable' go test -run Postgres ./internal/store
func TestPostgresLive(t *testing.T) {
	sc := pgTestConfig(t)
	a := openTest(t, "", sc)
	b := openTest(t, "", sc) // a second server on the same database
	p, err := a.AddProject("Shared", "")
	if err != nil {
		t.Fatal(err)
	}
	sa, _ := a.Project(p.ID)
	t1, err := sa.CreateTask("me", "ui", TaskInput{Title: "one", Labels: []string{"bug"}, Checklist: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := sa.AddComment("me", "ui", CommentInput{ID: t1.ID, Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	sb, err := b.Project(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Pull: b sees a's writes as remote changes, a doesn't see its own
	ctx := context.Background()
	a.sync.Pull(ctx)
	b.sync.Pull(ctx)
	sa.CreateTask("me", "ui", TaskInput{Title: "two"})
	if mine, _ := a.sync.Pull(ctx); mine {
		t.Fatal("a's own write counted as a remote change")
	}
	if theirs, _ := b.sync.Pull(ctx); !theirs {
		t.Fatal("b missed a's write")
	}
	if _, err := sb.AddComment("claude", "mcp", CommentInput{ID: t1.ID, Text: "reply", ReplyTo: c.ID}); err != nil {
		t.Fatal(err)
	}
	got, err := sb.Task(t1.ID)
	if err != nil || len(got.Comments) != 2 || got.Labels[0] != "bug" || got.Human {
		t.Fatalf("task on b = %+v %v", got, err)
	}
	docs, err := a.ExportState()
	if err != nil {
		t.Fatal(err)
	}
	c2 := openTest(t, t.TempDir()+"/k.db", nil)
	if err := c2.ImportState(docs); err != nil {
		t.Fatal("import pg export into sqlite:", err)
	}
}

// pgTestConfig makes a fresh schema for this test and returns a config whose connections use it.
func pgTestConfig(t *testing.T) *SyncConfig {
	t.Helper()
	raw := os.Getenv("AGENT_KANBAN_PG_LIVE")
	if raw == "" {
		t.Skip("set AGENT_KANBAN_PG_LIVE to a postgres:// url")
	}
	schema := fmt.Sprintf("t_%d", time.Now().UnixNano())
	sc := &SyncConfig{URL: raw, Interval: time.Second}
	a, err := newPostgres(sc, "")
	if err != nil {
		t.Fatal(err)
	}
	db, err := a.Connect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE SCHEMA ` + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Exec(`DROP SCHEMA ` + schema + ` CASCADE`); db.Close() })
	sep := "?"
	if strings.Contains(raw, "?") {
		sep = "&"
	}
	return &SyncConfig{URL: raw + sep + "search_path=" + schema, Interval: time.Second}
}
