package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/Rishang/agent-kanban/internal/store"
)

func TestMentionRe(t *testing.T) {
	re := mentionRe("claude")
	for s, want := range map[string]bool{
		"@claude please check": true, "hey @Claude.": true, "ok @claude": true, "(@claude)": true,
		"@agent look": true, "@Agent.": true, "@agents": false, "@pi no": false,
		"@claude-2 do it": false, "@claudes": false, "me@claude.dev": false, "claude": false, "@@claude": false,
	} {
		if re.MatchString(s) != want {
			t.Errorf("%q: want %v", s, want)
		}
	}
}

func TestTaskNum(t *testing.T) {
	for in, want := range map[string]string{"KB-12": "12", "kb-12": "12", "12": "12", "": ""} {
		if got := taskNum(in); got != want {
			t.Errorf("%q: got %q", in, got)
		}
	}
}

// Catch-up finds mentions in story comments as in task comments: new ones only, by people only.
func TestCatchUpStories(t *testing.T) {
	b := store.Board{Members: []store.Member{{Name: "me"}, {Name: "bot", Agent: true}}, Tasks: []store.Task{{ID: "KB-1"}}, Stories: []store.Story{{ID: "KB-2"}}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(b) }))
	defer srv.Close()
	w := watcher{base: srv.URL, name: "claude", project: "p", mention: mentionRe("claude"), only: map[string]bool{}, printed: map[int64]bool{}, seen: map[string]map[int64]bool{}}
	b.Stories[0].Comments = []store.Comment{{ID: 1, Who: "me", Text: "@claude from before the watch"}}
	if out := stdout(t, w.catchUp); out != "" {
		t.Fatalf("first look printed: %q", out)
	}
	b.Tasks[0].Comments = []store.Comment{{ID: 2, Who: "me", Text: "@claude on the task"}}
	b.Stories[0].Comments = append(b.Stories[0].Comments,
		store.Comment{ID: 3, Who: "me", Text: "@claude how fast?", Anchor: store.Anchor{Quote: "fast search"}},
		store.Comment{ID: 4, Who: "bot", Text: "@claude agents don't wake agents"})
	out := stdout(t, w.catchUp)
	want := "KB-1 #2 (project p) me: @claude on the task\nKB-2 #3 (project p) me on \"fast search\": @claude how fast?\n"
	if out != want {
		t.Fatalf("catch-up printed %q, want %q", out, want)
	}
}

// stdout runs fn and returns what it printed.
func stdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	fn()
	os.Stdout = old
	w.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}
