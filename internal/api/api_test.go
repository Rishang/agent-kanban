package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Rishang/agent-kanban/internal/store"
)

// The board's story ops: create, edit (status included: the board is where people set it), and delete, which
// needs the planned tasks the person was shown.
func TestStoryOps(t *testing.T) {
	d, err := store.Open(filepath.Join(t.TempDir(), "k.db"), "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	p, err := d.AddProject("p", "")
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(Handler(d, fstest.MapFS{}, http.NotFoundHandler(), http.NotFoundHandler()))
	t.Cleanup(ts.Close)
	op := func(name, body string, out any) (int, string) {
		t.Helper()
		r, err := http.Post(ts.URL+"/api/p/"+p.ID+"/"+name, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		if out != nil && r.StatusCode == 200 {
			json.Unmarshal(b, out)
		}
		return r.StatusCode, string(b)
	}

	var st store.Story
	if code, out := op("create_story", `{"title":"Search"}`, &st); code != 200 || st.ID != "KB-1" {
		t.Fatalf("create_story = %d %s", code, out)
	}
	var task store.Task
	op("create_task", `{"title":"index","story":"KB-1"}`, &task)
	if code, out := op("set_plan", `{"id":"`+task.ID+`","body":"# p"}`, nil); code != 200 {
		t.Fatalf("set_plan = %d %s", code, out)
	}
	if code, out := op("update_story", `{"id":"KB-1","status":"in-progress","labels":[]}`, &st); code != 200 || st.Status != "in-progress" {
		t.Fatalf("update_story = %d %s", code, out)
	}
	var b store.Board
	if r, err := http.Get(ts.URL + "/api/p/" + p.ID + "/board"); err != nil {
		t.Fatal(err)
	} else {
		json.NewDecoder(r.Body).Decode(&b)
		r.Body.Close()
	}
	if len(b.Stories) != 1 || b.Stories[0].Progress == nil || b.Stories[0].Progress.Plans != 1 || len(b.StoryStatuses) != 4 {
		t.Fatalf("board stories: %+v %v", b.Stories, b.StoryStatuses)
	}
	if code, out := op("delete_story", `{"id":"KB-1","confirm":[]}`, nil); code != 400 || !strings.Contains(out, task.ID) {
		t.Fatalf("delete_story without the plan confirmed = %d %s", code, out)
	}
	if code, out := op("delete_story", `{"id":"KB-1","confirm":["`+task.ID+`"]}`, nil); code != 200 {
		t.Fatalf("delete_story = %d %s", code, out)
	}
}
