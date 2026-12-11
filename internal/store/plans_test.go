package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPlans(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "k.db"), "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, _ := db.AddProject("Plans", "")
	s, _ := db.Project(p.ID)
	task, _ := s.CreateTask("me", "ui", TaskInput{Title: "feature"})
	inStory(t, s, task.ID)

	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Status: "draft"}); err == nil {
		t.Fatal("status without a plan accepted")
	}
	mdx := "---\ntitle: X\nstatus: draft\n---\nimport Foo from './foo'\n\n# Plan\n\n<Foo />\n"
	got, err := s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr(mdx)})
	if err != nil || got.PlanStatus != "draft" || got.PlanVersion != 1 || got.Plan != "# Plan\n\n<Foo />" {
		t.Fatalf("mdx plan: %+v %v", got, err)
	}
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Status: "approved"}); err == nil || !strings.Contains(err.Error(), "human") {
		t.Fatalf("agent approved its own plan: %v", err)
	}
	if _, err := s.SetPlan("me", "ui", PlanInput{ID: task.ID, Status: "approved", Version: 0}); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("approved a version the reviewer didn't see: %v", err)
	}
	if got, _ = s.SetPlan("me", "ui", PlanInput{ID: task.ID, Status: "approved", Version: 1}); got.PlanStatus != "approved" || got.PlanVersion != 1 {
		t.Fatalf("human approve: %+v", got)
	}
	// resending the same text with a stale status keeps the approval
	if got, _ = s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr(mdx)}); got.PlanStatus != "approved" || got.PlanVersion != 1 {
		t.Fatalf("resend reset approval: %+v", got)
	}
	// an agent can't rewrite an approved plan and call it implemented, by status or by front matter
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr("# Other plan"), Status: "implemented"}); err == nil {
		t.Fatal("unreviewed version marked implemented")
	}
	if got, _ = s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr("---\nstatus: implemented\n---\n# Other plan")}); got.PlanStatus != "awaiting" {
		t.Fatalf("front matter moved a plan past review: %+v", got)
	}
	s.SetPlan("me", "ui", PlanInput{ID: task.ID, Body: ptr(mdx)})
	s.SetPlan("me", "ui", PlanInput{ID: task.ID, Status: "approved", Version: 3})
	// a revision after approval goes back to review, as a new version
	if got, _ = s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr("# Plan v2")}); got.PlanStatus != "awaiting" || got.PlanVersion != 4 {
		t.Fatalf("revision: %+v", got)
	}
	// an html-plan-report page: status from its badge, but a page can't approve itself
	page := `<!DOCTYPE html><html><body><span class="badge status ok" data-status="approved">Approved</span></body></html>`
	if got, _ = s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr(page)}); got.PlanStatus != "awaiting" || got.PlanFormat != "html" || got.PlanVersion != 5 {
		t.Fatalf("html plan: %+v", got)
	}
	if got, _ = s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr(strings.Replace(page, "approved", "draft", 1))}); got.PlanStatus != "draft" {
		t.Fatalf("html status: %+v", got)
	}
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Status: "bogus"}); err == nil {
		t.Fatal("bad status accepted")
	}
	if got, _ = s.Task(task.ID); !strings.Contains(got.Plan, `data-status="draft"`) {
		t.Fatalf("not stored: %+v", got)
	}
	if got, _ = s.SetPlan("me", "ui", PlanInput{ID: task.ID, Body: ptr("")}); got.Plan != "" || got.PlanStatus != "" {
		t.Fatalf("remove: %+v", got)
	}
}

func TestPlanCodeImports(t *testing.T) {
	body, _ := ParsePlan("import X from './x'\n\n# Plan\n\n```python\nimport os\n```\n\n```js\nexport default 1\n```")
	if body != "# Plan\n\n```python\nimport os\n```\n\n```js\nexport default 1\n```" {
		t.Fatalf("body = %q", body)
	}
}

func TestPlanStaleEdit(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "k.db"), "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, _ := db.AddProject("Plans", "")
	s, _ := db.Project(p.ID)
	task, _ := s.CreateTask("me", "ui", TaskInput{Title: "feature"})
	inStory(t, s, task.ID)
	s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr("# v1")})
	s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr("# v2 from the agent")})
	if _, err := s.SetPlan("me", "ui", PlanInput{ID: task.ID, Version: 1, Body: ptr("# v1 edited"), Status: "awaiting"}); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("stale edit accepted: %v", err)
	}
	if got, _ := s.Task(task.ID); got.Plan != "# v2 from the agent" {
		t.Fatalf("plan = %q", got.Plan)
	}
	if got, err := s.SetPlan("me", "ui", PlanInput{ID: task.ID, Version: 2, Body: ptr("# v2 edited"), Status: "awaiting"}); err != nil || got.PlanVersion != 3 {
		t.Fatalf("current edit: %+v %v", got, err)
	}
}

func TestPlanUpdated(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "k.db"), "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, _ := db.AddProject("Dates", "")
	s, _ := db.Project(p.ID)
	task, _ := s.CreateTask("me", "ui", TaskInput{Title: "feature"})
	inStory(t, s, task.ID)
	if task.PlanUpdated != 0 {
		t.Fatalf("a task without a plan has a plan date: %d", task.PlanUpdated)
	}
	got, _ := s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr("# Plan")})
	if got.PlanUpdated == 0 || got.PlanUpdated != got.Updated {
		t.Fatalf("plan date not set: %+v", got)
	}
	time.Sleep(5 * time.Millisecond)
	s.AddComment("me", "ui", CommentInput{ID: task.ID, Text: "hello"}) // moves the task's own date, not the plan's
	stored, _ := s.Task(task.ID)
	if stored.PlanUpdated != got.PlanUpdated || stored.Updated <= got.Updated {
		t.Fatalf("a comment moved the plan date: plan %d, task %d (was %d)", stored.PlanUpdated, stored.Updated, got.Updated)
	}
	s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: ptr("")})
	if stored, _ = s.Task(task.ID); stored.PlanUpdated != 0 {
		t.Fatalf("removed plan keeps a date: %d", stored.PlanUpdated)
	}
}

// Deleting a plan keeps the numbering, so a later plan doesn't reuse versions old comments refer to;
// a plan finished with deviations explains why it can't become implemented.
func TestPlanRemoveKeepsVersion(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "k.db"), "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, _ := db.AddProject("V", "")
	s, _ := db.Project(p.ID)
	a, _ := s.CreateTask("me", "ui", TaskInput{Title: "A"})
	inStory(t, s, a.ID)
	v1, v2, none := "# one", "# two", ""
	s.SetPlan("bot", "mcp", PlanInput{ID: a.ID, Body: &v1})
	s.SetPlan("me", "ui", PlanInput{ID: a.ID, Status: "approved", Version: 1})
	s.SetPlan("bot", "mcp", PlanInput{ID: a.ID, Body: &v2, Status: "implemented-deviations"})
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: a.ID, Status: "implemented"}); err == nil || !strings.Contains(err.Error(), "deviations") {
		t.Fatalf("implemented after deviations: %v", err)
	}
	if got, _ := s.SetPlan("me", "ui", PlanInput{ID: a.ID, Body: &none}); got.Plan != "" || got.PlanStatus != "" {
		t.Fatalf("remove: %+v", got)
	}
	got, _ := s.SetPlan("bot", "mcp", PlanInput{ID: a.ID, Body: &v1})
	if got.PlanVersion != 3 || got.PlanStatus != "awaiting" || got.PlanApproved != 0 {
		t.Fatalf("re-added plan should continue at v3, unapproved: v%d %s approved=%d", got.PlanVersion, got.PlanStatus, got.PlanApproved)
	}
}

func TestSetPlanRejectsBadDiagrams(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "k.db"), "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, _ := db.AddProject("D", "")
	s, _ := db.Project(p.ID)
	task, _ := s.CreateTask("me", "ui", TaskInput{Title: "x"})
	inStory(t, s, task.ID)
	bad := "# Plan\n\n```mermaid\nflowchart LR\n  A[write (id)] --> B\n```\n"
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: &bad}); err == nil || !strings.Contains(err.Error(), "quote labels") {
		t.Fatalf("bad diagram accepted: %v", err)
	}
	if got, _ := s.Task(task.ID); got.Plan != "" {
		t.Fatal("rejected plan was saved")
	}
	if _, err := s.SetPlan("me", "ui", PlanInput{ID: task.ID, Body: &bad}); err != nil { // a human's edit is not blocked
		t.Fatal(err)
	}
	good := "# Plan\n\n```mermaid\nflowchart LR\n  A --> B\n```\n"
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: task.ID, Body: &good}); err != nil {
		t.Fatal(err)
	}
}
