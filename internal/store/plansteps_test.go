package store

import (
	"path/filepath"
	"strings"
	"testing"
)

func stepBoard(t *testing.T) *Store {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "k.db"), "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return planBoard(t, db, "", 0)
}

// Deleting a plan deletes the sub-tasks added for it that nobody has begun, and nothing else.
func TestRemovePlanDeletesUnstartedSteps(t *testing.T) {
	s := stepBoard(t)
	add := func(title, parent string) Task {
		t.Helper()
		k, err := s.CreateTask("bot", "mcp", TaskInput{Title: title, Parent: parent, Checklist: []string{"check"}})
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	must := func(_ Task, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	p := add("Planned", "")
	older := add("Older than the plan", p.ID)
	must(s.SetPlan("bot", "mcp", PlanInput{ID: p.ID, Body: ptr("# Plan")}))
	step := add("Step", p.ID)
	started, done, human, own, ticked := add("Started", p.ID), add("Done", p.ID), add("Human", p.ID), add("Own plan", p.ID), add("Ticked", p.ID)
	elsewhere := add("Unrelated", "")
	must(s.MoveTask("bot", "mcp", MoveInput{ID: started.ID, Column: "doing"}))
	must(s.MoveTask("me", "ui", MoveInput{ID: done.ID, Column: "done"}))
	yes := true
	must(s.UpdateTask("me", "ui", TaskPatch{ID: human.ID, Human: &yes}))
	must(s.SetPlan("bot", "mcp", PlanInput{ID: own.ID, Body: ptr("# Own")}))
	must(s.UpdateTask("bot", "mcp", TaskPatch{ID: ticked.ID, Checklist: &[]Check{{Text: "check", Done: true}}}))
	if _, err := s.AddComment("me", "ui", CommentInput{ID: step.ID, Text: "note"}); err != nil {
		t.Fatal(err)
	}

	b, err := s.Board()
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range b.Tasks { // what the board lists before you confirm
		if k.PlanStep != (k.ID == step.ID) {
			t.Errorf("%s %q: PlanStep = %v", k.ID, k.Title, k.PlanStep)
		}
	}

	// an agent without the delete permission can't delete them by removing the plan
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: p.ID, Body: ptr("")}); err == nil || !strings.Contains(err.Error(), step.ID) || !strings.Contains(err.Error(), "superseded") {
		t.Fatalf("agent removed the plan: %v", err)
	}
	if got, _ := s.Task(p.ID); got.PlanStatus != "awaiting" {
		t.Fatalf("refused removal changed the plan: %+v", got)
	}

	must(s.SetPlan("me", "ui", PlanInput{ID: p.ID, Body: ptr("")}))
	if _, err := s.Task(step.ID); err == nil {
		t.Error("the unstarted step is still there")
	}
	for _, k := range []Task{p, older, started, done, human, own, ticked, elsewhere} {
		if _, err := s.Task(k.ID); err != nil {
			t.Errorf("%q was deleted: %v", k.Title, err)
		}
	}
	if n, _ := s.CommentCounts(); n[step.ID] != 0 {
		t.Error("the deleted step's comments stay")
	}
	if ev, _ := s.Events(1); len(ev) != 1 || !strings.Contains(ev[0].Detail, step.ID) {
		t.Errorf("activity doesn't name the deleted step: %+v", ev)
	}
}

// Taking one task off a shared plan deletes nothing: the plan lives on. Removing the plan takes every task's steps.
func TestSharedPlanSteps(t *testing.T) {
	s := stepBoard(t)
	a, _ := s.CreateTask("me", "ui", TaskInput{Title: "A"})
	b, _ := s.CreateTask("me", "ui", TaskInput{Title: "B"})
	pl, err := s.SetPlan("bot", "mcp", PlanInput{ID: a.ID, Body: ptr("# Plan"), Tasks: []string{b.ID}})
	if err != nil {
		t.Fatal(err)
	}
	ka, _ := s.CreateTask("bot", "mcp", TaskInput{Title: "Step of A", Parent: a.ID})
	kb, _ := s.CreateTask("bot", "mcp", TaskInput{Title: "Step of B", Parent: b.ID})
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: b.ID, Body: ptr("")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Task(kb.ID); err != nil {
		t.Errorf("taking a task off the plan deleted its step: %v", err)
	}
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: pl.PlanID, Tasks: []string{b.ID}}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.Board()
	st.Settings.Perms["delete"] = true
	if err := s.SaveSettings("me", st.Settings); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: pl.PlanID, Body: ptr("")}); err != nil { // allowed to delete
		t.Fatal(err)
	}
	for _, k := range []Task{ka, kb} {
		if _, err := s.Task(k.ID); err == nil {
			t.Errorf("%q is still there", k.Title)
		}
	}
}

func has(s *Store, id string) bool { _, err := s.Task(id); return err == nil }

// Only sub-tasks an agent added for the plan are its steps: not a person's own, and not work that came under it later.
func TestStepsAreOnlyThePlansOwn(t *testing.T) {
	s := stepBoard(t)
	mk := func(via, title, parent string) Task {
		t.Helper()
		k, err := s.CreateTask("who", via, TaskInput{Title: title, Parent: parent})
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	a := mk("ui", "A", "")
	plan := mustPlan(t, s, "mcp", PlanInput{ID: a.ID, Body: ptr("# Plan")}).PlanID
	step, mine := mk("mcp", "Step", a.ID), mk("ui", "Mine", a.ID)
	late := mk("ui", "Joins later", "")
	before := mk("mcp", "Of the late one", late.ID)
	mustPlan(t, s, "mcp", PlanInput{ID: plan, Tasks: []string{late.ID}})
	moved := mk("mcp", "Moved in", "")
	if _, err := s.UpdateTask("bot", "mcp", TaskPatch{ID: moved.ID, Parent: &a.ID}); err != nil {
		t.Fatal(err)
	}
	// moving a step: an agent's move keeps it a step, a person's makes it theirs
	kept, freed := mk("mcp", "Detached by an agent", a.ID), mk("mcp", "Detached by a person", a.ID)
	for via, k := range map[string]Task{"mcp": kept, "ui": freed} {
		if _, err := s.UpdateTask("who", via, TaskPatch{ID: k.ID, Parent: ptr("")}); err != nil {
			t.Fatal(err)
		}
	}
	mustPlan(t, s, "ui", PlanInput{ID: plan, Body: ptr("")})
	for _, k := range []Task{mine, before, moved, freed} {
		if !has(s, k.ID) {
			t.Errorf("%q was deleted with the plan", k.Title)
		}
	}
	for _, k := range []Task{step, kept} {
		if has(s, k.ID) {
			t.Errorf("%q is still there", k.Title)
		}
	}
}

// Where new work lands in the in-progress column, a step there may have been begun: it stays.
func TestStepsBegunInTheFirstColumn(t *testing.T) {
	for name, cols := range map[string][]Column{
		"default is in progress": nil,
		"active and done":        {{ID: "active", Name: "Active"}, {ID: "done", Name: "Done", Role: RoleDone}},
	} {
		s := stepBoard(t)
		b, _ := s.Board()
		b.Settings.DefaultCol = "doing"
		if cols != nil {
			if err := s.SaveColumns("me", cols); err != nil {
				t.Fatal(name, err)
			}
			b.Settings.DefaultCol = "active"
		}
		if err := s.SaveSettings("me", b.Settings); err != nil {
			t.Fatal(name, err)
		}
		a, _ := s.CreateTask("me", "ui", TaskInput{Title: "A"})
		mustPlan(t, s, "mcp", PlanInput{ID: a.ID, Body: ptr("# Plan")})
		k, err := s.CreateTask("bot", "mcp", TaskInput{Title: "Step", Parent: a.ID})
		if err != nil {
			t.Fatal(name, err)
		}
		mustPlan(t, s, "ui", PlanInput{ID: a.ID, Body: ptr("")})
		if !has(s, k.ID) {
			t.Errorf("%s: a step in the working column was deleted", name)
		}
	}
	// assigned or linked: someone has it, whatever the column
	s := stepBoard(t)
	a, _ := s.CreateTask("me", "ui", TaskInput{Title: "A"})
	mustPlan(t, s, "mcp", PlanInput{ID: a.ID, Body: ptr("# Plan")})
	k, _ := s.CreateTask("bot", "mcp", TaskInput{Title: "Linked", Parent: a.ID, Link: "https://example.com/pr/1"})
	mustPlan(t, s, "ui", PlanInput{ID: a.ID, Body: ptr("")})
	if got, err := s.Task(k.ID); err != nil || got.StepOf != "" {
		t.Errorf("linked step: %+v %v; want it kept, and free of the deleted plan", got, err)
	}
}

// Taking the tasks off a shared plan one by one doesn't free its steps for an agent; a person taking one off does.
func TestTakingTasksOffOneByOne(t *testing.T) {
	s := stepBoard(t)
	a, _ := s.CreateTask("me", "ui", TaskInput{Title: "A"})
	b, _ := s.CreateTask("me", "ui", TaskInput{Title: "B"})
	plan := mustPlan(t, s, "mcp", PlanInput{ID: a.ID, Body: ptr("# Plan"), Tasks: []string{b.ID}}).PlanID
	k, _ := s.CreateTask("bot", "mcp", TaskInput{Title: "Step of B", Parent: b.ID})
	mustPlan(t, s, "mcp", PlanInput{ID: b.ID, Body: ptr("")})
	if got, _ := s.Task(k.ID); got.StepOf != plan {
		t.Errorf("an agent freed the step: %+v", got)
	}
	if _, err := s.SetPlan("bot", "mcp", PlanInput{ID: a.ID, Body: ptr("")}); err == nil || !strings.Contains(err.Error(), k.ID) {
		t.Errorf("an agent removed the plan with a step left: %v", err)
	}
	mustPlan(t, s, "ui", PlanInput{ID: plan, Tasks: []string{b.ID}})
	mustPlan(t, s, "ui", PlanInput{ID: b.ID, Body: ptr("")})
	if got, _ := s.Task(k.ID); got.StepOf != "" {
		t.Errorf("a person took B off, its step is still %s's", got.StepOf)
	}
}

// Boards from before step_of: agents' sub-tasks made after the plan are marked, also when the plan has no id yet.
func TestMarkStepsOnUpgrade(t *testing.T) {
	markStepsUpgrade(t, filepath.Join(t.TempDir(), "k.db"), nil)
}

func TestPostgresMarkStepsOnUpgrade(t *testing.T) { markStepsUpgrade(t, "", pgTestConfig(t)) }

func markStepsUpgrade(t *testing.T, path string, sc *SyncConfig) {
	db, err := Open(path, "me", sc)
	if err != nil {
		t.Fatal(err)
	}
	s := planBoard(t, db, "", 2) // KB-1 with a plan row, KB-2 with a plan kept on its task
	mk := func(via, parent string) string {
		k, err := s.CreateTask("who", via, TaskInput{Title: "sub", Parent: parent})
		if err != nil {
			t.Fatal(err)
		}
		return k.ID
	}
	want := map[string]bool{}
	for _, p := range []string{"KB-1", "KB-2"} {
		want[mk("mcp", p)] = false // older than the plan
		mustPlan(t, s, "mcp", PlanInput{ID: p, Body: ptr("# Plan of " + p)})
		want[mk("mcp", p)] = true
		want[mk("ui", p)] = false
	}
	for _, q := range []string{
		`UPDATE tasks SET plan='# Old',plan_status='awaiting',plan_version=1,plan_id='' WHERE id='KB-2'`,
		`DELETE FROM plans WHERE id NOT IN (SELECT plan_id FROM tasks)`,
		`ALTER TABLE tasks DROP COLUMN step_of`,
	} {
		if _, err := db.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	if db, err = Open(path, "me", sc); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, _ = db.Project(s.pid)
	for id, step := range want {
		k, err := s.Task(id)
		if err != nil {
			t.Fatal(err)
		}
		p, _ := s.Task(k.Parent)
		if got := k.StepOf != "" && k.StepOf == p.PlanID; got != step {
			t.Errorf("%s under %s (%s): step_of %q, want a step: %v", id, p.ID, p.PlanID, k.StepOf, step)
		}
	}
}

// A task's steps follow it to a plan still to be approved, never to an approved one.
func TestStepsJoiningAnotherPlan(t *testing.T) {
	s := stepBoard(t)
	mk := func(via, title, parent string) string {
		k, err := s.CreateTask("who", via, TaskInput{Title: title, Parent: parent})
		if err != nil {
			t.Fatal(err)
		}
		return k.ID
	}
	a, b := mk("ui", "A", ""), mk("ui", "B", "")
	first := mustPlan(t, s, "mcp", PlanInput{ID: a, Body: ptr("# First")}).PlanID
	k := mk("mcp", "Step", a)
	other := mustPlan(t, s, "mcp", PlanInput{ID: b, Body: ptr("# Other")})
	mustPlan(t, s, "ui", PlanInput{ID: b, Status: PlanApproved, Version: other.PlanVersion})
	carrier := mk("mcp", "Carrier", "")
	if _, err := s.UpdateTask("bot", "mcp", TaskPatch{ID: k, Parent: &carrier}); err != nil {
		t.Fatal(err)
	}
	mustPlan(t, s, "mcp", PlanInput{ID: other.PlanID, Tasks: []string{carrier}})
	if got, _ := s.Task(k); got.StepOf != first {
		t.Errorf("joining an approved plan made the step %q's, want %s's", got.StepOf, first)
	}
	mustPlan(t, s, "mcp", PlanInput{ID: carrier, Body: ptr("")})
	own := mustPlan(t, s, "mcp", PlanInput{ID: carrier, Body: ptr("# Own")}).PlanID
	if got, _ := s.Task(k); got.StepOf != own {
		t.Errorf("the step is %q's, want the new plan %s's", got.StepOf, own)
	}
}

// An export carries the steps; one naming a plan that isn't there loses the mark.
func TestStepsImport(t *testing.T) {
	s := stepBoard(t)
	a, _ := s.CreateTask("me", "ui", TaskInput{Title: "A"})
	plan := mustPlan(t, s, "mcp", PlanInput{ID: a.ID, Body: ptr("# Plan")}).PlanID
	k, _ := s.CreateTask("bot", "mcp", TaskInput{Title: "Step", Parent: a.ID})
	b, err := s.Board()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{plan, ""} {
		if err := s.Import("me", b); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.Task(k.ID); got.StepOf != want {
			t.Errorf("step_of after import = %q, want %q", got.StepOf, want)
		}
		for i := range b.Tasks {
			if b.Tasks[i].ID == k.ID {
				b.Tasks[i].StepOf = "KBP-999"
			}
		}
	}
}
