package mcpserver

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rishang/agent-kanban/internal/store"
)

// TestMain gives this package its own turso-go library cache. turso-go extracts its library into
// a shared cache without locking, so with a cold cache (fresh CI runner) this package and
// internal/store, run in parallel by go test ./..., can read it half-written ("hash sum mismatch").
// ponytail: per-package cache, ~20 MB extracted per run; drop it once turso-go writes the file atomically.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "turso-go-cache-")
	if err != nil {
		panic(err)
	}
	os.Setenv("TURSO_GO_CACHE_DIR", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func testServer(t *testing.T) *httptest.Server {
	t.Helper()
	ts, _ := testBoard(t)
	return ts
}

// testBoard is testServer plus the project's store, for a test to change what a human would on the board.
func testBoard(t *testing.T) (*httptest.Server, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	d, err := store.Open(filepath.Join(dir, "k.db"), "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	p, err := d.AddProject("p", dir)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(Handler(d, func() string { return p.ID }, "test", "http://x"))
	t.Cleanup(ts.Close)
	s, err := d.Project(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	return ts, s
}

// do sends a request and returns its status and body; hdr is "Key: value" pairs.
func do(t *testing.T, method, url, body string, hdr ...string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hdr {
		k, v, _ := strings.Cut(h, ": ")
		req.Header.Set(k, v)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return r.StatusCode, string(b)
}

func TestUTCP(t *testing.T) {
	ts := testServer(t)
	code, body := do(t, "GET", ts.URL+"/utcp?agent=bot", "")
	var m struct {
		UTCP  string `json:"utcp_version"`
		Ver   string `json:"manual_version"`
		Tools []struct {
			Name   string
			Inputs struct{ Properties map[string]any }
			Tmpl   map[string]any `json:"tool_call_template"`
		}
	}
	if err := json.Unmarshal([]byte(body), &m); err != nil || code != 200 {
		t.Fatalf("manual = %d %v: %s", code, err, body)
	}
	if m.UTCP == "" || m.Ver != "test" || len(m.Tools) < 10 {
		t.Fatalf("manual: %+v", m)
	}
	ct := m.Tools[0]
	if ct.Tmpl["url"] != "http://x/utcp/"+ct.Name+"?agent=bot" || ct.Tmpl["body_field"] != "body" || ct.Inputs.Properties["body"] == nil {
		t.Errorf("tool %s: %+v %+v", ct.Name, ct.Tmpl, ct.Inputs)
	}
	if code, _ := do(t, "GET", ts.URL+"/utcp?agent=evil", "", "Sec-Fetch-Site: cross-site"); code != http.StatusForbidden {
		t.Errorf("cross-site manual GET = %d, want 403 (it would add agent evil as a member)", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/mcp?agent=evil", "", "Sec-Fetch-Site: cross-site"); code != http.StatusForbidden {
		t.Errorf("cross-site /mcp GET = %d, want 403", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/utcp?agent=bot", "", "Sec-Fetch-Site: same-origin"); code != 200 {
		t.Errorf("same-origin manual GET = %d, want 200", code)
	}
	if strings.Contains(fmt.Sprint(ct.Tmpl), "auth") {
		t.Errorf("no token set, but the manual declares auth: %v", ct.Tmpl)
	}

	call := func(tool, body string, hdr ...string) (int, string) {
		return do(t, "POST", ts.URL+"/utcp/"+tool+"?agent=bot", body, hdr...)
	}
	if code, out := call("create_task", `{"title":"via utcp"}`, "Content-Type: application/json"); code != 200 || !strings.Contains(out, "via utcp") {
		t.Errorf("create_task = %d %s", code, out)
	}
	// UTCP clients send a call without arguments with no body and no Content-Type
	if code, out := call("list_tasks", ""); code != 200 || !strings.Contains(out, "via utcp") {
		t.Errorf("list_tasks without a body = %d %s", code, out)
	}
	if code, out := do(t, "POST", ts.URL+"/utcp/create_task?agent=bot&title=flat", ""); code != 400 || !strings.Contains(out, `under "body"`) {
		t.Errorf("flat arguments = %d %s, want 400 with a hint", code, out)
	}
	if code, _ := call("create_task", `{"title":"csrf"}`, "Sec-Fetch-Site: cross-site"); code != http.StatusForbidden {
		t.Errorf("cross-site post = %d, want 403", code)
	}
	if code, _ := call("nope", `{}`); code != 400 {
		t.Errorf("unknown tool = %d, want 400", code)
	}
	if code, _ := call("get_task", `{"id":"KB-999"}`); code != 400 {
		t.Errorf("tool error = %d, want 400", code)
	}
}

func TestToken(t *testing.T) {
	t.Setenv("AGENT_KANBAN_TOKEN", "s3cret")
	ts := testServer(t)

	for _, bad := range []string{"", "Bearer nope", "s3cret", "Basic s3cret"} {
		if code, _ := do(t, "GET", ts.URL+"/utcp", "", "Authorization: "+bad); code != http.StatusUnauthorized {
			t.Errorf("auth %q = %d, want 401", bad, code)
		}
	}
	for _, ok := range []string{"Bearer s3cret", "bearer s3cret", "  Bearer  s3cret "} {
		if code, _ := do(t, "GET", ts.URL+"/utcp", "", "Authorization: "+ok); code != 200 {
			t.Errorf("auth %q = %d, want 200", ok, code)
		}
	}
	_, body := do(t, "GET", ts.URL+"/utcp", "", "Authorization: Bearer s3cret")
	if !strings.Contains(body, `"api_key":"Bearer ${TOKEN}"`) || strings.Contains(body, "s3cret") {
		t.Errorf("manual must declare ${TOKEN} auth and never leak the token")
	}
	if code, _ := do(t, "POST", ts.URL+"/utcp/list_tasks", `{}`); code != http.StatusUnauthorized {
		t.Errorf("call without token = %d, want 401", code)
	}

	// /mcp is behind the same token
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	mcpHdr := []string{"Content-Type: application/json", "Accept: application/json, text/event-stream"}
	if code, _ := do(t, "POST", ts.URL+"/mcp", list, mcpHdr...); code != http.StatusUnauthorized {
		t.Errorf("/mcp without token = %d, want 401", code)
	}
	if code, _ := do(t, "POST", ts.URL+"/mcp", list, append(mcpHdr, "Authorization: Bearer s3cret")...); code != 200 {
		t.Errorf("/mcp with token = %d, want 200", code)
	}
}

// The story tools end to end: stories are created and read over MCP, and agents can't set a
// story's status or (by default) delete one.
func TestStoryTools(t *testing.T) {
	ts, s := testBoard(t)
	call := func(tool, body string) (int, string) {
		t.Helper()
		return do(t, "POST", ts.URL+"/utcp/"+tool+"?agent=bot", body, "Content-Type: application/json")
	}
	if code, out := call("create_story", `{"title":"Search"}`); code != 200 || !strings.Contains(out, "Created story KBS-1") {
		t.Fatalf("create_story = %d %s", code, out)
	}
	if code, out := call("create_task", `{"title":"index","story":"1"}`); code != 200 || !strings.Contains(out, "KB-2") {
		t.Fatalf("create_task in a story = %d %s", code, out)
	}
	if code, out := call("set_plan", `{"id":"2","body":"# p"}`); code != 200 || !strings.Contains(out, "v1 awaiting") {
		t.Errorf("set_plan = %d %s", code, out)
	}
	if code, out := call("get_story", `{"id":"KBS-1"}`); code != 200 || !strings.Contains(out, "0/1 plans implemented") || !strings.Contains(out, `KB-2 [todo]`) || !strings.Contains(out, "⊂KBS-1") {
		t.Errorf("get_story = %d %s", code, out)
	}
	// comments on a story: an agent replies to a passage of its description, get_story lists the thread
	s.UpdateStory("me", "ui", store.StoryPatch{ID: "KBS-1", Description: new("## Goal\nfast search")})
	c, err := s.AddComment("me", "ui", store.CommentInput{ID: "KBS-1", Text: "how fast?", Anchor: &store.Anchor{Quote: "fast search", Section: "Goal"}})
	if err != nil {
		t.Fatal(err)
	}
	if code, out := call("add_comment", fmt.Sprintf(`{"id":"1","text":"under 100 ms","reply_to":%d}`, c.ID)); code != 200 || !strings.Contains(out, "/#"+s.ProjectID()+"/stories/KBS-1") {
		t.Errorf("add_comment on a story = %d %s", code, out)
	}
	s.AddComment("me", "ui", store.CommentInput{ID: "KBS-1", Text: "ship it"})
	// as get_plan does: the open passage threads with what to do, plain comments in full
	if code, out := call("get_story", `{"id":"1"}`); code != 200 || !strings.Contains(out, "Revise the description (update_story) for each") ||
		!strings.Contains(out, fmt.Sprintf(`- #%d [Goal] "fast search", me: how fast?`+"\n  - bot: under 100 ms", c.ID)) || !strings.Contains(out, " me:\nship it") {
		t.Errorf("get_story comments = %d %s", code, out)
	}
	s.ResolveComment("me", "ui", "KBS-1", c.ID, true)
	if _, out := call("get_story", `{"id":"1"}`); strings.Contains(out, "[Goal]") || strings.Contains(out, "under 100 ms") {
		t.Errorf("get_story lists a resolved thread: %s", out)
	}
	if code, out := call("list_stories", ""); code != 200 || !strings.Contains(out, `story KBS-1 [open] "Search"`) {
		t.Errorf("list_stories = %d %s", code, out)
	}
	if code, out := call("update_story", `{"id":"1","status":"done"}`); code != 400 || !strings.Contains(out, "human") {
		t.Errorf("update_story status = %d %s", code, out)
	}
	if code, out := call("update_story", `{"id":"1","title":"Search v2"}`); code != 200 || !strings.Contains(out, "Search v2") {
		t.Errorf("update_story = %d %s", code, out)
	}
	if code, out := call("delete_story", `{"id":"1"}`); code != 400 || !strings.Contains(out, "permission denied") {
		t.Errorf("delete_story without the delete permission = %d %s", code, out)
	}

	// with the permission: a human-only task is hidden from get_story and stops an agent's delete
	b, _ := s.Board()
	b.Settings.Perms["delete"] = true
	if err := s.SaveSettings("me", b.Settings); err != nil {
		t.Fatal(err)
	}
	human := true
	if _, err := s.UpdateTask("me", "ui", store.TaskPatch{ID: "KB-2", Human: &human}); err != nil {
		t.Fatal(err)
	}
	if code, out := call("get_story", `{"id":"1"}`); code != 200 || strings.Contains(out, "KB-2 [") || !strings.Contains(out, "1 human-only task(s) hidden") {
		t.Errorf("get_story with a human-only task = %d %s", code, out)
	}
	if code, out := call("delete_story", `{"id":"1"}`); code != 400 || !strings.Contains(out, "human-only") {
		t.Errorf("delete_story over a human-only task = %d %s", code, out)
	}
	human = false
	s.UpdateTask("me", "ui", store.TaskPatch{ID: "KB-2", Human: &human})
	if code, out := call("delete_story", `{"id":"1"}`); code != 200 || !strings.Contains(out, "Deleted story KBS-1") {
		t.Errorf("delete_story = %d %s", code, out)
	}
	if t2, _ := s.Task("KB-2"); t2.Plan == "" || t2.Story != "" {
		t.Errorf("task after delete_story: %+v", t2)
	}
}

// A bare number finds the item that has it: a story, a task, or a story from before stories had their own prefix.
func TestBareStoryNumber(t *testing.T) {
	ts, s := testBoard(t)
	b, err := s.Board()
	if err != nil {
		t.Fatal(err)
	}
	b.Stories = []store.Story{{ID: "KB-1", Title: "Older"}}
	if err := s.Import("me", b); err != nil {
		t.Fatal(err)
	}
	s.CreateStory("me", "ui", store.StoryInput{Title: "Newer"})
	s.CreateTask("me", "ui", store.TaskInput{Title: "Job"})
	for _, c := range [][3]string{{"get_story", "1", "Older"}, {"get_story", "2", "Newer"}, {"get_task", "3", "Job"}} {
		code, out := do(t, "POST", ts.URL+"/utcp/"+c[0]+"?agent=bot", `{"id":"`+c[1]+`"}`, "Content-Type: application/json")
		if code != 200 || !strings.Contains(out, c[2]) {
			t.Errorf("%s %s = %d %s, want %s", c[0], c[1], code, out, c[2])
		}
	}
}

// Agents share one plan between tasks, read it from any of them, by its own id or from a sub-task, and are told
// not to start building before it is approved.
func TestSharedPlanTools(t *testing.T) {
	ts, s := testBoard(t)
	call := func(tool, body string, want ...string) string {
		t.Helper()
		_, out := do(t, "POST", ts.URL+"/utcp/"+tool+"?agent=bot", body, "Content-Type: application/json")
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%s %s: no %q in\n%s", tool, body, w, out)
			}
		}
		return out
	}
	for _, title := range []string{"One", "Two"} {
		s.CreateTask("me", "ui", store.TaskInput{Title: title})
	}
	s.CreateTask("me", "ui", store.TaskInput{Title: "Part", Parent: "KB-1"})
	call("set_plan", `{"id":"1","body":"# Search\n\nstep","tasks":["2"]}`, "Plan KBP-4 of KB-1, also covers KB-2 is v1 awaiting")
	call("list_plans", `{}`, "1 plan(s)", `KBP-4 {v1 awaiting} "Search" of KB-1 "One", KB-2 "Two"`)
	for _, id := range []string{"1", "4", "KBP-4"} {
		call("get_plan", `{"id":"`+id+`"}`, "plan KBP-4 of KB-1", "also covers KB-2")
	}
	call("get_plan", `{"id":"3"}`, "KB-3 has no plan of its own; it is a sub-task of KB-1", "plan KBP-4 of KB-1", "step")
	call("get_task", `{"id":"3"}`, "plan: KBP-4 v1 awaiting", "it is the parent's")
	call("get_task", `{"id":"4"}`, "KBP-4 is a plan, not a task")
	call("start_task", `{"id":"3"}`, "Its plan KBP-4 (of KB-1) is awaiting: don't build")
	if _, err := s.SetPlan("me", "ui", store.PlanInput{ID: "KBP-4", Status: "approved", Version: 1}); err != nil {
		t.Fatal(err)
	}
	if out := call("start_task", `{"id":"2"}`); strings.Contains(out, "don't build") {
		t.Errorf("approved plan still warned about: %s", out)
	}
	call("add_comment", `{"id":"4","text":"done"}`, "Commented on KB-1")
}

// set_plan asks for the plan's tasks until there are some, so the human sees them before approving.
func TestSetPlanAsksForTasks(t *testing.T) {
	ts, s := testBoard(t)
	call := func(tool, body string) string {
		t.Helper()
		_, out := do(t, "POST", ts.URL+"/utcp/"+tool+"?agent=bot", body, "Content-Type: application/json")
		return out
	}
	for _, title := range []string{"Checklist", "Sub-tasks", "Shared", "Shared too"} {
		s.CreateTask("me", "ui", store.TaskInput{Title: title})
	}
	const ask, keep = "No tasks yet", "Keep its sub-tasks and checklist in step"
	if out := call("set_plan", `{"id":"1","body":"# One"}`); !strings.Contains(out, ask) {
		t.Errorf("plan without tasks: %s", out)
	}
	call("update_progress", `{"id":"1","add":["Step"]}`)
	if out := call("set_plan", `{"id":"1","body":"# One, revised"}`); strings.Contains(out, ask) || !strings.Contains(out, keep) {
		t.Errorf("revised plan with a checklist: %s", out)
	}
	call("create_task", `{"title":"Part","parent":"2"}`)
	if out := call("set_plan", `{"id":"2","body":"# Two"}`); strings.Contains(out, ask) || strings.Contains(out, keep) {
		t.Errorf("first version with a sub-task: %s", out)
	}
	if out := call("set_plan", `{"id":"3","body":"# Three","tasks":["4"]}`); strings.Contains(out, ask) {
		t.Errorf("a shared plan's tasks are its list: %s", out)
	}
	part, err := s.CreateTask("me", "ui", store.TaskInput{Title: "Part of 4", Parent: "KB-4"})
	if err != nil {
		t.Fatal(err)
	}
	// a sub-task can't have sub-tasks: only the checklist is on offer
	if out := call("set_plan", `{"id":"`+part.ID+`","body":"# Part"}`); !strings.Contains(out, ask) || strings.Contains(out, "create_tasks") {
		t.Errorf("plan on a sub-task: %s", out)
	}
	call("set_plan", `{"id":"2","status":"superseded"}`)
	if out := call("start_task", `{"id":"2"}`); !strings.Contains(out, "is superseded: don't build") {
		t.Errorf("no warning for a superseded plan: %s", out)
	}
}

// Removing a plan takes its unstarted sub-tasks along, which an agent may do only with the delete permission.
func TestRemovePlanTool(t *testing.T) {
	ts, s := testBoard(t)
	call := func(tool, body, want string) {
		t.Helper()
		if _, out := do(t, "POST", ts.URL+"/utcp/"+tool+"?agent=bot", body, "Content-Type: application/json"); !strings.Contains(out, want) {
			t.Errorf("%s %s: no %q in\n%s", tool, body, want, out)
		}
	}
	s.CreateTask("me", "ui", store.TaskInput{Title: "Planned"})
	call("set_plan", `{"id":"1","body":"# Plan"}`, "Plan KBP-2")
	call("create_task", `{"title":"Step","parent":"1"}`, "Created KB-3")
	call("set_plan", `{"id":"1","body":""}`, "agents may not delete tasks")
	if ev, _ := s.Events(1); len(ev) != 1 || ev[0].Action != "was blocked from" || ev[0].TaskID != "KB-1" {
		t.Errorf("the refusal is not in Activity: %+v", ev)
	}
	b, err := s.Board()
	if err != nil {
		t.Fatal(err)
	}
	b.Settings.Perms["delete"] = true
	if err := s.SaveSettings("me", b.Settings); err != nil {
		t.Fatal(err)
	}
	call("set_plan", `{"id":"1","body":""}`, "Removed the plan of KB-1 and its unstarted sub-tasks KB-3")
}

// Agents link tasks, see the links from both sides, and can't start a blocked task in any way.
func TestBlockedTools(t *testing.T) {
	ts, s := testBoard(t)
	call := func(tool, body string, want ...string) string {
		t.Helper()
		_, out := do(t, "POST", ts.URL+"/utcp/"+tool+"?agent=bot", body, "Content-Type: application/json")
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%s %s: no %q in\n%s", tool, body, w, out)
			}
		}
		return out
	}
	move := func(id, col string) {
		t.Helper()
		if _, err := s.MoveTask("me", "ui", store.MoveInput{ID: id, Column: col}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.CreateTask("me", "ui", store.TaskInput{Title: "Secret", Column: "todo", Human: true}); err != nil {
		t.Fatal(err)
	}
	call("create_task", `{"title":"Page","column":"todo","blocked_by":["1"]}`, "Created KB-2")
	call("create_task", `{"title":"Part","column":"todo","parent":"2"}`, "Created KB-3")

	for _, out := range []string{
		call("start_task", `{"id":"2"}`, "KB-2 is blocked by KB-1 [todo]. Pick another task (next_task), or ask the user"),
		call("start_task", `{"id":"3"}`, "KB-3 is blocked by KB-1 [todo]"), // through its parent
		call("move_task", `{"id":"2","column":"In Progress"}`, "KB-2 is blocked by KB-1 [todo]"),
		call("create_task", `{"title":"Sneak","column":"doing","blocked_by":["1"]}`, "is blocked by KB-1 [todo]"),
		call("create_task", `{"title":"Sneak","column":"doing","parent":"2"}`, "is blocked by KB-1 [todo]"),
		call("create_task", `{"title":"Sneak","column":"review","blocked_by":["1"]}`, "is blocked by KB-1 [todo]"),
		call("move_task", `{"id":"3","column":"review"}`, "KB-3 is blocked by KB-1 [todo]"),
		call("finish_task", `{"id":"3","summary":"done"}`, "KB-3 is blocked by KB-1 [todo]"), // it was never started
		call("next_task", `{}`, "Nothing to pick up: 1 task(s) are blocked: KB-3 by KB-1"),
		call("list_tasks", `{}`, `"Page" ⛔KB-1`, `"Part" ↳KB-2 ⛔KB-1`),
		call("get_task", `{"id":"2"}`, "waits for: KB-1 [todo]"),
		call("get_task", `{"id":"3"}`, "its parent waits for: KB-1 [todo]"),
	} {
		if strings.Contains(out, "Secret") {
			t.Errorf("a human-only blocker's title is shown: %s", out)
		}
	}
	call("get_task", `{"id":"1"}`, "holds up: KB-2 [todo], KB-3 [todo]")
	b, err := s.Board()
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Tasks) != 3 {
		t.Errorf("a refused create left a task: %d tasks", len(b.Tasks))
	}
	was := b.Settings.DefaultCol
	b.Settings.DefaultCol = "doing" // without a column a new task goes there
	if err := s.SaveSettings("me", b.Settings); err != nil {
		t.Fatal(err)
	}
	call("create_task", `{"title":"Sneak","blocked_by":["1"]}`, "is blocked by KB-1 [todo]")
	b.Settings.DefaultCol = was
	if err := s.SaveSettings("me", b.Settings); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"KB-2", "KB-3"} {
		if o, _ := s.Task(id); o.Assignee != "" || o.Column != "todo" || len(o.Comments) != 0 {
			t.Errorf("a refused start or finish changed the task: %+v", o)
		}
	}

	move("KB-1", "review")
	call("start_task", `{"id":"3"}`, "KB-3 is blocked by KB-1 [review]")
	move("KB-1", "done")
	if out := call("start_task", `{"id":"3"}`, "Started KB-3"); strings.Contains(out, "note:") {
		t.Errorf("note about a finished blocker: %s", out)
	}
	move("KB-1", "todo") // reopened: work under way goes on, with a note
	const note = "note: KB-1 [todo], which this waits for, is not finished"
	call("start_task", `{"id":"3"}`, "Started KB-3", note)
	call("next_task", `{}`, "Next: KB-3", note)
	call("finish_task", `{"id":"3","summary":"done"}`, "Finished KB-3")
	call("start_task", `{"id":"3"}`, "Started KB-3", note) // changes asked for in review

	call("update_task", `{"id":"2","blocked_by":["kb-3"]}`, "KB-2 can't wait for its own sub-task KB-3")
	call("update_task", `{"id":"2","blocked_by":["1"]}`, "Updated KB-2") // as it is: a retry is no error
	call("update_task", `{"id":"2","blocked_by":[]}`, "Updated KB-2")
	if out := call("get_task", `{"id":"2"}`); strings.Contains(out, "waits for") {
		t.Errorf("the links were not cleared: %s", out)
	}
}

// Items of one create_tasks call name each other by title, since they have no ids yet.
func TestCreateTasksLinks(t *testing.T) {
	ts, s := testBoard(t)
	_, out := do(t, "POST", ts.URL+"/utcp/create_tasks?agent=bot", `{"tasks":[
		{"title":"Add the API"},
		{"title":"Build the page","blocked_by":["add the api ","1"]},
		{"title":"Bad","priority":"medium","labels":["nope"]},
		{"title":"After bad","blocked_by":["Bad"]},
		{"title":"Twin"},{"title":"twin"},
		{"title":"After twin","blocked_by":["Twin"]},
		{"title":"Too early","blocked_by":["Last"]},
		{"title":"Last","blocked_by":["2"]}]}`, "Content-Type: application/json")
	for _, w := range []string{"Created 5 task(s)", "4 failed", `"Bad" is neither a task's id nor the title of an earlier item that was created`, `more than one earlier item is titled "Twin"`,
		`"Last" is neither a task's id`} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in\n%s", w, out)
		}
	}
	for id, want := range map[string]string{"KB-2": "KB-1", "KB-5": "KB-2"} {
		if got, err := s.Task(id); err != nil || strings.Join(got.BlockedBy, ",") != want {
			t.Errorf("%s waits for %v (%v), want %s", id, got.BlockedBy, err, want)
		}
	}
}
