package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Rishang/agent-kanban/internal/store"
)

var cols = []store.Column{{ID: "todo", Name: "Todo"}, {ID: "doing", Name: "In Progress", WIP: 1}, {ID: "review", Name: "Review"}, {ID: "done", Name: "Done"}}

func TestResolvers(t *testing.T) {
	for in, want := range map[string]string{"doing": "doing", "In Progress": "doing", "in progress": "doing", "REVIEW": "review"} {
		if got, err := resolveColumn(cols, in); err != nil || got != want {
			t.Errorf("resolveColumn(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := resolveColumn(cols, "wip"); err == nil || !strings.Contains(err.Error(), "doing (In Progress)") {
		t.Errorf("unknown column error should list valid ones: %v", err)
	}
	for role, want := range map[string]string{"todo": "todo", "in_progress": "doing", "review": "review", "done": "done"} {
		if c, ok := store.ColByRole(cols, role); !ok || c.ID != want {
			t.Errorf("colByRole(%s) = %v %v", role, c.ID, ok)
		}
	}
	if got := resolveLabels([]store.Label{{Name: "Bug"}}, []string{"bug", "#BUG", "new"}); strings.Join(got, ",") != "Bug,Bug,new" {
		t.Errorf("resolveLabels = %v", got)
	}
	for in, want := range map[string]string{"12": "KB-12", " kb-12 ": "KB-12", "KB-3": "KB-3"} {
		if got := normID("KB", in); got != want {
			t.Errorf("normID(%q) = %q", in, got)
		}
	}
	cl := []store.Check{{Text: "write tests"}, {Text: "write docs"}, {Text: "ship"}}
	if i, err := findItem(cl, "SHIP"); err != nil || i != 2 {
		t.Errorf("findItem text = %d %v", i, err)
	}
	if i, err := findItem(cl, "1"); err != nil || i != 1 {
		t.Errorf("findItem index = %d %v", i, err)
	}
	if _, err := findItem(cl, "write"); err == nil {
		t.Error("ambiguous text should fail")
	}
	if _, err := findItem(cl, "9"); err == nil {
		t.Error("out of range should fail")
	}
	if _, err := findItem(cl[:1], " "); err == nil {
		t.Error("an empty item should fail, not match everything")
	}
}

func TestPickNext(t *testing.T) {
	tasks := []store.Task{
		{ID: "KB-1", Column: "todo", Priority: "low", Pos: 0},
		{ID: "KB-2", Column: "todo", Priority: "urgent", Pos: 1, Human: true},   // human-only: skipped
		{ID: "KB-3", Column: "todo", Priority: "high", Pos: 2, Assignee: "bob"}, // someone else's
		{ID: "KB-4", Column: "todo", Priority: "high", Pos: 3, Due: "2026-12-01"},
		{ID: "KB-5", Column: "todo", Priority: "high", Pos: 4},
		{ID: "KB-6", Column: "doing", Priority: "low", Assignee: "bob"},
	}
	best, reason, alts := pickNext(cols, tasks, "claude")
	if best == nil || best.ID != "KB-4" || len(alts) != 2 || alts[0].ID != "KB-5" {
		t.Fatalf("pickNext = %+v %q %+v", best, reason, alts)
	}
	if !strings.Contains(reason, "WIP limit") {
		t.Errorf("full in-progress column should be mentioned: %q", reason)
	}
	// an unknown priority (imported board) ranks last, not first
	if best, _, _ := pickNext(cols, append(tasks, store.Task{ID: "KB-7", Column: "todo", Priority: "", Pos: -1}), "claude"); best == nil || best.ID != "KB-4" {
		t.Fatalf("unknown priority picked first: %+v", best)
	}
	// a closed task assigned to you is not "in progress"
	withClosed := append([]store.Column{{ID: "closed", Name: "Closed", Role: store.RoleClosed}}, cols...) // Closed first, as on new boards
	if best, _, _ := pickNext(withClosed, append(tasks, store.Task{ID: "KB-8", Column: "closed", Assignee: "claude"}), "claude"); best == nil || best.ID != "KB-4" {
		t.Fatalf("closed task picked as in progress: %+v", best)
	}
	for i, want := range []string{"closed", "todo", "in_progress", "review", "done"} {
		if got := store.ColRole(withClosed, i); got != want {
			t.Errorf("colRole(%s) = %q, want %q", withClosed[i].ID, got, want)
		}
	}
	plain := []store.Column{{ID: "closed", Role: store.RoleClosed}, {ID: "backlog"}, {ID: "next"}, {ID: "shipped", Role: store.RoleDone}}
	if c, ok := store.ColByRole(plain, "in_progress"); !ok || c.ID != "next" {
		t.Errorf("in_progress fallback = %v %v, want next", c.ID, ok)
	}
	if c, ok := store.ColByRole(plain, "todo"); !ok || c.ID != "backlog" {
		t.Errorf("todo = %v %v, want backlog", c.ID, ok)
	}
	tasks = append(tasks, store.Task{ID: "KB-7", Column: "doing", Assignee: "claude"})
	if best, reason, _ := pickNext(cols, tasks, "claude"); best == nil || best.ID != "KB-7" || !strings.Contains(reason, "already") {
		t.Fatalf("own in-progress task first: %+v %q", best, reason)
	}
}

func TestPickNextSubtasks(t *testing.T) {
	tasks := []store.Task{
		{ID: "KB-1", Column: "todo", Priority: "urgent"},              // parent with an open sub-task: skipped
		{ID: "KB-2", Column: "todo", Priority: "low", Parent: "KB-1"}, // the sub-task is the work
		{ID: "KB-3", Column: "todo", Priority: "high"},                // parent whose sub-tasks are all done
		{ID: "KB-4", Column: "done", Parent: "KB-3"},
	}
	best, _, alts := pickNext(cols, tasks, "claude")
	if best == nil || best.ID != "KB-3" || len(alts) != 1 || alts[0].ID != "KB-2" {
		t.Fatalf("pickNext = %+v %+v", best, alts)
	}
	if got := subProgress(cols, tasks); got["KB-1"] != "0/1" || got["KB-3"] != "1/1" {
		t.Errorf("subProgress = %v", got)
	}
	if got := openSubs(cols, tasks); len(got["KB-1"]) != 1 || len(got["KB-3"]) != 0 {
		t.Errorf("openSubs = %v", got)
	}
}

// The tasks of a plan exist before it is approved, so next_task must not hand them out until then.
func TestPickNextUnapprovedPlan(t *testing.T) {
	tasks := []store.Task{
		{ID: "KB-1", Column: "todo", Priority: "urgent", PlanID: "KBP-9", PlanStatus: "awaiting"},
		{ID: "KB-2", Column: "todo", Priority: "urgent", Parent: "KB-1"}, // under its parent's plan
		{ID: "KB-3", Column: "todo", Priority: "high", PlanID: "KBP-8", PlanStatus: "draft"},
		{ID: "KB-4", Column: "todo", Priority: "high", Parent: "KB-1", PlanID: "KBP-7", PlanStatus: "approved"}, // its own plan counts
		{ID: "KB-5", Column: "todo", Priority: "low"},
	}
	best, _, alts := pickNext(cols, tasks, "claude")
	if best == nil || best.ID != "KB-4" || len(alts) != 1 || alts[0].ID != "KB-5" {
		t.Fatalf("pickNext = %+v %+v", best, alts)
	}
	if best, reason, _ := pickNext(cols, tasks[:3], "claude"); best != nil || !strings.Contains(reason, "KB-2 (KBP-9), KB-3 (KBP-8)") {
		t.Fatalf("only unapproved work: %+v %q", best, reason)
	}
	tasks[0].PlanStatus = "superseded" // replaced: its sub-tasks are not to be built either
	if best, _, _ := pickNext(cols, tasks[:3], "claude"); best != nil {
		t.Fatalf("superseded plan's sub-task picked: %+v", best)
	}
	tasks[0].PlanStatus = "approved"
	if best, _, _ := pickNext(cols, tasks[:3], "claude"); best == nil || best.ID != "KB-2" {
		t.Fatalf("approved plan's sub-task not picked: %+v", best)
	}
}

// Work already in progress is returned even when its plan isn't approved, but not as work to finish; a step stays held
// when an agent moves it out from under its plan.
func TestPickNextHeldWork(t *testing.T) {
	mine := store.Task{ID: "KB-1", Column: "doing", Assignee: "claude", PlanID: "KBP-9", PlanStatus: "awaiting"}
	if best, reason, _ := pickNext(cols, []store.Task{mine}, "claude"); best == nil || !strings.Contains(reason, "KBP-9 is not approved") || strings.Contains(reason, "finish it") {
		t.Errorf("in progress, not approved: %+v %q", best, reason)
	}
	mine.Assignee = "bob"
	loose := store.Task{ID: "KB-2", Column: "todo", StepOf: "KBP-9"}
	if best, _, _ := pickNext(cols, []store.Task{mine, loose}, "claude"); best != nil {
		t.Errorf("a step moved off its plan was offered: %+v", best)
	}
	// nor under a task whose own plan is approved
	loose.Parent = "KB-3"
	ok := store.Task{ID: "KB-3", Column: "todo", Assignee: "bob", PlanID: "KBP-10", PlanStatus: "approved"}
	if best, _, _ := pickNext(cols, []store.Task{mine, loose, ok}, "claude"); best != nil {
		t.Errorf("a step moved under an approved plan was offered: %+v", best)
	}
}

// A blocked task is not offered, nor is a sub-task of a blocked parent; when nothing is left, the reply says why.
func TestPickNextBlocked(t *testing.T) {
	tasks := []store.Task{
		{ID: "KB-1", Column: "review", Priority: "high"},
		{ID: "KB-2", Column: "todo", Priority: "urgent", BlockedBy: []string{"KB-1"}},
		{ID: "KB-3", Column: "doing", Assignee: "bob", BlockedBy: []string{"KB-1", "KB-2"}},
		{ID: "KB-4", Column: "todo", Priority: "urgent", Parent: "KB-3", PlanID: "KBP-9", PlanStatus: "awaiting"},
		{ID: "KB-5", Column: "todo", Priority: "low"},
	}
	if best, _, alts := pickNext(cols, tasks, "claude"); best == nil || best.ID != "KB-5" || len(alts) != 0 {
		t.Fatalf("pickNext = %+v %+v", best, alts)
	}
	best, reason, _ := pickNext(cols, tasks[:4], "claude")
	if best != nil || !strings.Contains(reason, "2 task(s) are blocked: KB-2 by KB-1, KB-4 by KB-1 and KB-2; ") || !strings.Contains(reason, "KB-4 (KBP-9)") {
		t.Fatalf("only blocked work: %+v %q", best, reason)
	}
	tasks[0].Column = "done"
	if best, _, _ := pickNext(cols, tasks, "claude"); best == nil || best.ID != "KB-2" {
		t.Fatalf("not ready once its blocker is done: %+v", best)
	}
}

func TestAgentSchema(t *testing.T) {
	for name, sc := range map[string]any{"input": agentSchema[store.TaskInput](), "patch": agentSchema[store.TaskPatch](), "many": agentSchema[CreateMany]()} {
		b, _ := json.Marshal(sc)
		if strings.Contains(string(b), `"due"`) {
			t.Errorf("%s schema still has due: %s", name, b)
		}
		if !strings.Contains(string(b), `"enum":["","urgent","high","medium","low"`) {
			t.Errorf("%s schema has no priority enum: %s", name, b)
		}
	}
}

func TestListPlans(t *testing.T) {
	tasks := []store.Task{
		{ID: "KB-1", PlanID: "KBP-7", Title: "Offline", Plan: "# Offline task list\n\nQueue edits in SQLite so they survive restarts.\n\n## Steps\nUse a sync worker.", PlanStatus: "awaiting", PlanVersion: 2, Updated: 2},
		{ID: "KB-2", PlanID: "KBP-8", Title: "Push", Plan: "# Android 15 push\n\nCreate a notification channel.\n\n## Risks\nOEM battery savers.", PlanStatus: "approved", PlanVersion: 1, Updated: 3},
		{ID: "KB-3", PlanID: "KBP-9", Title: "Page", PlanFormat: "html", PlanStatus: "draft", PlanVersion: 1, Updated: 1,
			Plan: `<!DOCTYPE html><html><head><style>.x{}</style></head><body><h1>Cache &amp; prompts</h1><p class="lede">Reuse the prompt cache.</p><p>offline mention</p></body></html>`},
		{ID: "KB-4", Title: "No plan"},
		{ID: "KB-6", PlanID: "KBP-7", Title: "Mine", Plan: "# Offline task list", PlanStatus: "awaiting", PlanVersion: 2, Human: true},
	}
	out, err := listPlans(tasks, PlansInput{}, "u/")
	if err != nil || !strings.HasPrefix(out, "3 plan(s)") || !strings.Contains(out, `KBP-9 {v1 draft} "Cache & prompts" of KB-3 "Page"`) ||
		!strings.Contains(out, "Reuse the prompt cache.") || !strings.Contains(out, `KBP-7 {v2 awaiting} "Offline task list" of KB-1 "Offline"`) || strings.Contains(out, "KB-6") || !strings.Contains(out, "Queue edits in SQLite so they survive restarts.") ||
		strings.Index(out, "KB-2") > strings.Index(out, "KB-1") {
		t.Fatalf("list = %s %v", out, err)
	}
	out, _ = listPlans(tasks, PlansInput{Query: "offline sqlite"}, "u/")
	if !strings.HasPrefix(out, "2 plan(s)") || strings.Index(out, "KB-1") > strings.Index(out, "KB-3") || strings.Contains(out, "KB-2 ") {
		t.Fatalf("bm25 = %s", out)
	}
	out, _ = listPlans(tasks, PlansInput{Regex: `(?i)oem|channel`}, "u/")
	if !strings.HasPrefix(out, "1 plan(s)") || !strings.Contains(out, "match: Create a notification channel.") {
		t.Fatalf("regex = %s", out)
	}
	if out, _ = listPlans(tasks, PlansInput{Status: "approved"}, "u/"); !strings.HasPrefix(out, "1 plan(s)") {
		t.Fatalf("status = %s", out)
	}
	if _, err := listPlans(tasks, PlansInput{Regex: "("}, "u/"); err == nil {
		t.Fatal("bad regex accepted")
	}
}

func TestPlanText(t *testing.T) {
	page := "<!DOCTYPE html><html><head><style>x{}</style></head><body><nav>On this page</nav><h1>Fix &amp; ship</h1><script>1</script></body></html>"
	if got := planText(page); got != "Fix & ship" {
		t.Errorf("planText = %q", got)
	}
}

func TestPlanCommentsText(t *testing.T) {
	task := store.Task{PlanVersion: 2, Comments: []store.Comment{
		{ID: 1, Who: "me", Text: "plain"},
		{ID: 2, Who: "noobi", Text: "what about\nWindows?", Anchor: store.Anchor{Quote: "temp file, rename", Section: "Proposed approach", PlanVersion: 1}},
		{ID: 3, Who: "claude", Text: "changed", ReplyTo: 2},
		{ID: 4, Who: "noobi", Text: "done", Resolved: true, Anchor: store.Anchor{Quote: "old"}},
	}}
	out := openPassages(task.Comments, "plan", task.PlanVersion, "Revise the plan")
	for _, want := range []string{"(1)", `#2 [Proposed approach] "temp file, rename" (made on v1), noobi: what about Windows?`, "  - claude: changed", "reply_to"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "plain") || strings.Contains(out, `"old"`) {
		t.Fatalf("plain or resolved comment listed:\n%s", out)
	}
	if openPassages(nil, "plan", 0, "Revise the plan") != "" {
		t.Fatal("no comments should add nothing")
	}
	// get_story lists the rest in full: the plain comment, not the passage threads (open or resolved)
	if got := store.PlainComments(task.Comments); len(got) != 1 || got[0].ID != 1 {
		t.Fatalf("PlainComments = %+v", got)
	}
}

func TestStarted(t *testing.T) {
	cs := []store.Column{{ID: "backlog", Name: "Backlog"}, {ID: "todo", Name: "To do"}, {ID: "doing", Name: "In progress"}, {ID: "review", Name: "Review"},
		{ID: "stage", Name: "Staging"}, {ID: "done", Name: "Done", Role: store.RoleDone}, {ID: "no", Name: "Not planned", Role: store.RoleClosed}}
	for id, want := range map[string]bool{"": false, "backlog": false, "todo": false, "doing": true, "review": true, "stage": true, "done": true, "no": false} {
		if got := started(cs, id); got != want {
			t.Errorf("started(%q) = %v", id, got)
		}
	}
	for board, want := range map[string]string{
		"todo doing blocked review done": "doing review done", // blocked tasks may be parked between in progress and review
		"todo doing stage done":          "doing done",        // no review column
		"review todo doing done":         "doing done",        // review before in progress
	} {
		var cs []store.Column
		for _, id := range strings.Fields(board) {
			cs = append(cs, store.Column{ID: id, Name: id})
		}
		var got []string
		for _, c := range cs {
			if started(cs, c.ID) {
				got = append(got, c.ID)
			}
		}
		if strings.Join(got, " ") != want {
			t.Errorf("board %q: started in %v, want %q", board, got, want)
		}
	}
}
