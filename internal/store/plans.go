package store

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Rishang/agent-kanban/internal/validators"
)

// PlanStatuses is a plan's lifecycle, from the html-plan-report skill:
// draft → awaiting → approved → implemented (or implemented-deviations); superseded when re-planned.
var PlanStatuses = []string{"draft", "awaiting", "approved", "implemented", "implemented-deviations", "superseded"}

// PlanApproved is the status only a human may set (from the board UI).
const PlanApproved = "approved"

// PlanBlocksBuild reports whether a plan in this status must not be built from: anything but approved or built. No plan
// ("") blocks nothing.
func PlanBlocksBuild(status string) bool {
	return status != "" && status != PlanApproved && status != "implemented" && status != "implemented-deviations"
}

// A plan is its own item (KBP-7) with one text, version, approval and set of passage comments. It covers one or more
// tasks; a task is on at most one plan. A plan has no life without tasks: removing or deleting the last one drops it.

type PlanInput struct {
	ID     string  `json:"id" jsonschema:"a task on the plan (or to give a plan), or the plan's id, e.g. KBP-7"`
	Path   string  `json:"path,omitempty" jsonschema:"plan file inside the project folder (relative or absolute): .md/.mdx, or an html-plan-report page (its _assets are inlined); cheaper than body for long plans"`
	Body   *string `json:"body,omitempty" jsonschema:"the plan as markdown, MDX or a standalone HTML page instead of path (replaces the old one; empty string takes the task off its plan; with a plan id, removes the plan from all its tasks. Deleting a plan this way also deletes its sub-tasks nobody has started, which needs the delete permission)"`
	Status string  `json:"status,omitempty" jsonschema:"draft, awaiting, implemented, implemented-deviations or superseded (approved is set by a human on the board)"`
	// Tasks are put on the plan next to ID.
	Tasks []string `json:"tasks,omitempty" jsonschema:"more tasks this same plan covers, e.g. [\"13\",\"14\"]: they share its text, version and approval. Each must have no plan of its own"`
	// Version is the plan version the reviewer was shown; the board sends it so Approve can't sign off a newer, unseen version.
	Version int `json:"version,omitempty" jsonschema:"leave out: the board sends the version a human reviewed"`
}

var (
	frontRe  = regexp.MustCompile(`(?s)\A\s*---\r?\n(.*?)\r?\n---[ \t]*(\r?\n|\z)`)
	statusRe = regexp.MustCompile(`(?m)^status:\s*["']?([a-z-]+)["']?\s*$`)
	htmlStRe = regexp.MustCompile(`data-status="([a-z-]+)"`) // html-plan-report's status badge
)

// MaxPlan is the largest plan body accepted. A standalone html-plan-report page is about 70 KB.
const MaxPlan = 1 << 20

// IsHTMLPlan reports whether a plan is a full HTML page (html-plan-report) rather than markdown.
func IsHTMLPlan(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s[:min(len(s), 64)]))
	return strings.HasPrefix(s, "<!doctype html") || strings.HasPrefix(s, "<html")
}

// ParsePlan turns a markdown or MDX plan into the stored body: front matter and MDX import/export lines
// are removed, and front matter's `status:` is returned.
func ParsePlan(src string) (body, status string) {
	if IsHTMLPlan(src) {
		if m := htmlStRe.FindStringSubmatch(src); m != nil {
			status = m[1]
		}
		return strings.TrimSpace(src), status
	}
	if m := frontRe.FindStringSubmatch(src); m != nil {
		if sm := statusRe.FindStringSubmatch(m[1]); sm != nil {
			status = sm[1]
		}
		src = src[len(m[0]):]
	}
	// only the leading MDX import/export lines: the same words inside code blocks are plan content. JSX tags are left to the sanitizer
	return strings.TrimSpace(src[len(mdxHeadRe.FindString(src)):]), status
}

// PlanPrefix is the id prefix of a project's plans: KBP for KB. The number comes from the tasks' counter, as with stories.
func PlanPrefix(prefix string) string { return prefix + "P" }

// leadCompare orders the tasks of a plan, and leadOrder is the same in SQL. The first is its lead task: what a plan
// id stands for where a task is needed. Agents can't touch human-only tasks, so those come last.
func leadCompare(a, b Task) int {
	human := func(t Task) int { return map[bool]int{true: 1}[t.Human] }
	return cmp.Or(cmp.Compare(human(a), human(b)), cmp.Compare(a.Created, b.Created), cmp.Compare(a.ID, b.ID))
}

const leadOrder = ` ORDER BY human, created, id`

// PlanTasks groups the tasks that have a plan by plan, lead task first, in the order the plans first appear.
func PlanTasks(tasks []Task) [][]Task {
	at := map[string]int{}
	var out [][]Task
	for _, t := range tasks {
		if t.PlanID == "" {
			continue
		}
		i, ok := at[t.PlanID]
		if !ok {
			i = len(out)
			at[t.PlanID], out = i, append(out, nil)
		}
		out[i] = append(out[i], t)
	}
	for _, ts := range out {
		slices.SortFunc(ts, leadCompare)
	}
	return out
}

// planTask is the lead task of plan id; any other id is returned as it is.
func planTask(q querier, pid, id string) (string, error) {
	if id == "" {
		return id, nil
	}
	var lead string
	err := q.QueryRow(`SELECT id FROM tasks WHERE project=? AND plan_id=?`+leadOrder+` LIMIT 1`, pid, id).Scan(&lead)
	if errors.Is(err, sql.ErrNoRows) {
		return id, nil
	}
	return lead, err
}

// otherPlanTasks lists the tasks on plan besides task id, lead task first.
func otherPlanTasks(q querier, pid, plan, id string) (ids []string, err error) {
	rows, err := dumpRows(q, `SELECT id FROM tasks WHERE project=? AND plan_id=? AND id<>?`+leadOrder, pid, plan, id)
	for _, r := range rows {
		ids = append(ids, r["id"].(string))
	}
	return ids, err
}

// PlanTask is planTask for callers outside a write; an id that is no plan's comes back unchanged.
func (s *Store) PlanTask(id string) string {
	if t, err := planTask(s.db, s.pid, id); err == nil {
		return t
	}
	return id
}

// savePlan writes the plan fields of t as plan t.PlanID.
func savePlan(tx *sql.Tx, pid string, t Task) error {
	_, err := tx.Exec(`INSERT INTO plans(project,id,body,status,version,path,approved,updated) VALUES (?,?,?,?,?,?,?,?)
		ON CONFLICT(project,id) DO UPDATE SET body=excluded.body,status=excluded.status,version=excluded.version,path=excluded.path,approved=excluded.approved,updated=excluded.updated`,
		pid, t.PlanID, t.Plan, t.PlanStatus, t.PlanVersion, t.PlanPath, t.PlanApproved, t.PlanUpdated)
	return err
}

// movePassages moves the passage threads of a task to the plan it is now on, or a removed plan's to its task.
func movePassages(tx *sql.Tx, pid, from, to string) error {
	_, err := tx.Exec(`UPDATE comments SET task_id=? WHERE project=? AND task_id=? AND (quote<>'' OR reply_to IN
		(SELECT id FROM comments WHERE project=? AND task_id=? AND quote<>''))`, to, pid, from, pid, from)
	return err
}

// adoptPlans gives every plan that is still part of its task (written before plans had their own table) an id and a
// row in plans. The ids depend only on the rows, so machines loading the same document agree on them.
func adoptPlans(tx *sql.Tx, pid string) error {
	rows, err := dumpRows(tx, `SELECT id FROM tasks WHERE project=? AND plan<>'' AND plan_id='' ORDER BY created, id`, pid)
	if err != nil || len(rows) == 0 {
		return err
	}
	st, err := getSettings(tx, pid)
	if err != nil {
		return err
	}
	for _, r := range rows {
		task := r["id"].(string)
		id, err := nextID(tx, pid, PlanPrefix(cmp.Or(st.Prefix, "KB")))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO plans(project,id,body,status,version,path,approved,updated)
			SELECT project,CAST(? AS TEXT),plan,plan_status,plan_version,plan_path,plan_approved,plan_updated FROM tasks WHERE project=? AND id=?`, id, pid, task); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE tasks SET plan_id=?,plan='',plan_status='',plan_path='',plan_approved=0,plan_updated=0 WHERE project=? AND id=?`, id, pid, task); err != nil {
			return err
		}
		if err := movePassages(tx, pid, task, id); err != nil {
			return err
		}
		if _, err := tx.Exec(markSteps+` AND project=? AND parent=?`, pid, task); err != nil {
			return err
		}
	}
	return nil
}

// adoptAllPlans runs adoptPlans on every project when the database is opened.
func (d *DB) adoptAllPlans() error {
	var n int
	if err := d.db.QueryRow(`SELECT count(*) FROM tasks WHERE plan<>'' AND plan_id=''`).Scan(&n); err != nil || n == 0 {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	tx, err := d.begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ps, err := dumpRows(tx, `SELECT id FROM projects ORDER BY id`)
	if err != nil {
		return err
	}
	for _, p := range ps {
		if err := adoptPlans(tx, p["id"].(string)); err != nil {
			return err
		}
	}
	if err := d.commit(tx, ""); err != nil {
		return err
	}
	d.nudgeSync()
	return nil
}

// dropUnusedPlans deletes the plans, with their comments, that no task is on any more.
func dropUnusedPlans(tx *sql.Tx, pid string) error {
	const unused = ` FROM plans WHERE project=? AND id NOT IN (SELECT plan_id FROM tasks WHERE project=?)`
	if _, err := tx.Exec(`DELETE FROM comments WHERE project=? AND task_id IN (SELECT id`+unused+`)`, pid, pid, pid); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE`+unused, pid, pid); err != nil {
		return err
	}
	return freeSteps(tx, pid)
}

// markSteps sets step_of on the sub-tasks agents added for a plan before step_of existed: those an agent created after
// the first plan of their parent was written. Activity is the only record of that; without it a sub-task is left alone.
const markSteps = `UPDATE tasks SET step_of=(SELECT p.plan_id FROM tasks p WHERE p.project=tasks.project AND p.id=tasks.parent)
	WHERE step_of='' AND parent<>'' AND EXISTS (SELECT 1 FROM tasks p JOIN events made ON made.project=p.project
		WHERE p.project=tasks.project AND p.id=tasks.parent AND p.plan_id<>'' AND made.task_id=tasks.id AND made.action='created' AND made.via='mcp'
		AND made.id>(SELECT min(e.id) FROM events e WHERE e.project=p.project AND e.task_id=p.id AND e.action='updated the plan of'))`

// freeSteps turns the steps of plans that are gone into ordinary tasks.
func freeSteps(tx *sql.Tx, pid string) error {
	_, err := tx.Exec(`UPDATE tasks SET step_of='' WHERE project=? AND step_of<>'' AND step_of NOT IN (SELECT id FROM plans WHERE project=?)`, pid, pid)
	return err
}

// PlanSteps lists, by plan id, the steps (Task.StepOf) deleted with the plan: those nobody has begun, which would be
// left as ordinary tasks to pick up. Kept: anything assigned, linked, ticked or moved on, human-only tasks and those
// with a plan of their own.
func PlanSteps(cols []Column, st Settings, tasks []Task) map[string][]Task {
	waiting := map[string]bool{st.DefaultCol: true}
	if c, ok := ColByRole(cols, "todo"); ok {
		waiting[c.ID] = true
	}
	if c, ok := ColByRole(cols, "in_progress"); ok {
		delete(waiting, c.ID)
	}
	for i, c := range cols { // new work may land in any of these; there a step can have been begun
		if r := ColRole(cols, i); r == "in_progress" || r == "review" || r == RoleDone || r == RoleClosed {
			delete(waiting, c.ID)
		}
	}
	out := map[string][]Task{}
	for _, t := range tasks {
		if t.StepOf != "" && t.PlanID == "" && !t.Human && waiting[t.Column] && t.Assignee == "" && t.Link == "" &&
			!slices.ContainsFunc(t.Checklist, func(c Check) bool { return c.Done }) {
			out[t.StepOf] = append(out[t.StepOf], t)
		}
	}
	return out
}

// PermError is a write refused because agents lack a permission (a key of PermNames).
type PermError struct{ Perm, msg string }

func (e *PermError) Error() string { return e.msg }

// deletePlanSteps deletes the plan's steps nobody has begun (PlanSteps) and returns their ids. An agent needs the
// delete permission, as for deleting them one by one.
func (s *Store) deletePlanSteps(tx *sql.Tx, via, plan string) (ids []string, err error) {
	cols, err := getColumns(tx, s.pid)
	if err != nil {
		return nil, err
	}
	st, err := getSettings(tx, s.pid)
	if err != nil {
		return nil, err
	}
	tasks, err := getTasks(tx, s.pid, nil)
	if err != nil {
		return nil, err
	}
	for _, k := range PlanSteps(cols, st, tasks)[plan] {
		ids = append(ids, k.ID)
	}
	if len(ids) > 0 && via != "ui" && !st.Perms["delete"] {
		return nil, &PermError{"delete", fmt.Sprintf("removing %s also deletes its sub-tasks nobody has started (%s), and agents may not delete tasks on this board. Set status=superseded instead (next_task then skips them), or ask the user to delete the plan on the board", plan, strings.Join(ids, ", "))}
	}
	for _, id := range ids {
		if err := deleteTasks(tx, s.pid, `id=?`, id); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// removePlan takes task t off its plan; the last task, or whole, deletes the plan and its steps nobody has begun. While
// the plan lives on, t's steps stay its steps, unless a person takes t off. A linked file is left alone. The
// task keeps the version, so a later plan on it continues the numbering: the plan's comments, which go back to the
// task, still say which version they were about.
func (s *Store) removePlan(tx *sql.Tx, via string, t *Task, whole bool) (Event, error) {
	if t.PlanID == "" {
		return Event{}, nil
	}
	others, err := otherPlanTasks(tx, s.pid, t.PlanID, t.ID)
	if err != nil {
		return Event{}, err
	}
	e := Event{Action: "removed the plan of", TaskID: t.ID}
	now := time.Now().UnixMilli()
	if !whole && len(others) > 0 {
		e.Detail = t.PlanID + " stays on " + strings.Join(others, ", ")
		if _, err = tx.Exec(`UPDATE tasks SET plan_id='',plan_version=?,updated=? WHERE project=? AND id=?`, t.PlanVersion, now, s.pid, t.ID); err == nil && via == "ui" {
			_, err = tx.Exec(`UPDATE tasks SET step_of='' WHERE project=? AND parent=? AND step_of=?`, s.pid, t.ID, t.PlanID)
		}
	} else {
		if len(others) > 0 {
			e.Detail = t.PlanID + ", also off " + strings.Join(others, ", ")
		}
		if via != "ui" {
			human, err := humanTasks(tx, s.pid, `plan_id=?`, t.PlanID)
			if err != nil {
				return Event{}, err
			}
			if len(human) > 0 {
				return Event{}, fmt.Errorf("%s is also the plan of human-only task(s) %s, which agents don't change; ask the user to remove it on the board", t.PlanID, strings.Join(human, ", "))
			}
		}
		gone, err := s.deletePlanSteps(tx, via, t.PlanID)
		if err != nil {
			return Event{}, err
		}
		if len(gone) > 0 {
			t.RemovedSteps = gone
			t.BlockedBy = slices.DeleteFunc(t.BlockedBy, func(id string) bool { return slices.Contains(gone, id) })
			e.Detail = strings.TrimPrefix(e.Detail+"; deleted its unstarted sub-tasks "+strings.Join(gone, ", "), "; ")
		}
		if err := movePassages(tx, s.pid, t.PlanID, t.ID); err != nil {
			return Event{}, err
		}
		if _, err := tx.Exec(`UPDATE tasks SET plan_id='',plan_version=?,updated=? WHERE project=? AND plan_id=?`, t.PlanVersion, now, s.pid, t.PlanID); err != nil {
			return Event{}, err
		}
		if err := dropUnusedPlans(tx, s.pid); err != nil {
			return Event{}, err
		}
	}
	t.PlanID, t.Plan, t.PlanStatus, t.PlanPath, t.PlanFormat, t.PlanApproved, t.PlanUpdated, t.Updated = "", "", "", "", "", 0, 0, now
	return e, err
}

// tasksToAdd checks the tasks to put on t's plan and returns the ones that aren't on it yet.
func (s *Store) tasksToAdd(tx *sql.Tx, via string, t Task, ids []string) (add []string, err error) {
	for _, id := range ids {
		o, err := getTask(tx, s.pid, id)
		if err != nil {
			return nil, err
		}
		switch {
		case o.ID == t.ID || slices.Contains(add, o.ID) || o.PlanID != "" && o.PlanID == t.PlanID:
			continue
		case o.PlanID != "":
			return nil, fmt.Errorf("%s already has a plan, %s; a task is on one plan at most. Take it off that one first (set_plan id=%s body=\"\"; if it is the only task on that plan, this deletes the plan and its sub-tasks nobody has started)", o.ID, o.PlanID, o.ID)
		case o.Human && via != "ui":
			return nil, fmt.Errorf("%s is a human-only task; agents don't change it", o.ID)
		}
		add = append(add, o.ID)
	}
	return add, nil
}

// putOnPlan links task id to plan, with the passage threads it has from an earlier plan. Its steps come along only to a
// plan a human has yet to approve: joining an approved one must not free the steps of one that isn't.
func putOnPlan(tx *sql.Tx, pid, id, plan string) error {
	if _, err := tx.Exec(`UPDATE tasks SET plan_id=? WHERE project=? AND id=?`, plan, pid, id); err != nil {
		return err
	}
	var status string
	if err := tx.QueryRow(`SELECT status FROM plans WHERE project=? AND id=?`, pid, plan).Scan(&status); err != nil {
		return err
	}
	if PlanBlocksBuild(status) {
		if _, err := tx.Exec(`UPDATE tasks SET step_of=? WHERE project=? AND parent=? AND step_of<>''`, plan, pid, id); err != nil {
			return err
		}
	}
	return movePassages(tx, pid, id, plan)
}

// joinFilePlan puts t, about to be linked to the plan file rel, on the plan that already has that file, if any: one
// file is one plan, however many tasks link it.
func (s *Store) joinFilePlan(tx *sql.Tx, t *Task, rel string) (joined bool, err error) {
	var plan string
	err = tx.QueryRow(`SELECT id FROM plans WHERE project=? AND path=? ORDER BY id LIMIT 1`, s.pid, rel).Scan(&plan)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if t.PlanID != "" {
		return false, fmt.Errorf("%s is the file of plan %s, and %s has its own plan %s. To share %s, first take the task off its plan (set_plan id=%s body=\"\"; if it is the only task on that plan, this deletes the plan and its sub-tasks nobody has started)", rel, plan, t.ID, t.PlanID, plan, t.ID)
	}
	if err := putOnPlan(tx, s.pid, t.ID, plan); err != nil {
		return false, err
	}
	*t, err = getTask(tx, s.pid, t.ID)
	return true, err
}

// SetPlan writes the plan of a task (in.ID: one of its tasks, or the plan's id) and/or its status, and puts more tasks on it. A new body bumps the version and, unless a status is given,
// asks for review again (awaiting). Only the UI may approve: an agent can't sign off its own plan.
// With storage = files the plan is also a file in the repo (see planfile.go), written in the same transaction.
func (s *Store) SetPlan(who, via string, in PlanInput) (t Task, err error) {
	if t, err := s.Task(in.ID); err == nil && t.PlanID == "" {
		s.pullBeforeID() // the plan will get a new id
	}
	undo := func() {} // puts the plan file back when the write is not saved, or is retried
	err = s.write(who, via, func(tx *sql.Tx) (Event, error) {
		undo()
		undo = func() {}
		in := in // a retried write (Postgres) must start from the caller's input, not the last attempt's
		given := in.ID
		if in.ID, err = planTask(tx, s.pid, in.ID); err != nil {
			return Event{}, err
		}
		if t, err = getTask(tx, s.pid, in.ID); err != nil {
			return Event{}, err
		}
		st, err := getSettings(tx, s.pid)
		if err != nil {
			return Event{}, err
		}
		dir, err := s.projectDir(tx, s.pid)
		if err != nil {
			return Event{}, err
		}
		files := st.Storage == StorageFiles
		linked, joined := t.PlanPath, false
		if in.Path != "" {
			if in.Body != nil {
				return Event{}, errors.New("give path or body, not both")
			}
			content, rel, err := ReadPlanFile(dir, in.Path)
			if err != nil {
				return Event{}, err
			}
			in.Body = &content
			if files {
				if rel != linked {
					if joined, err = s.joinFilePlan(tx, &t, rel); err != nil {
						return Event{}, err
					}
				}
				t.PlanPath = rel // linked: later edits to the file come back as new versions
			}
		}
		status := strings.ToLower(strings.TrimSpace(in.Status))
		if in.Body == nil && status == "" && len(in.Tasks) == 0 {
			return Event{}, errors.New("give the plan (path or body), a status, or tasks to put on it")
		}
		add, err := s.tasksToAdd(tx, via, t, in.Tasks)
		if err != nil {
			return Event{}, err
		}
		changed := false
		if in.Body != nil {
			body, fm := ParsePlan(*in.Body)
			// RefreshPlans reads the file outside the write lock. If the file holds something else by now (the
			// board wrote a newer version, or the editor saved again), this import is stale: drop it, or it
			// would roll the board back. The newer file content comes in on the next refresh.
			if via == "file" && files && t.PlanPath != "" {
				if cur, _, err := ReadPlanFile(dir, t.PlanPath); err != nil {
					return Event{}, nil
				} else if fb, _ := ParsePlan(cur); fb != body {
					return Event{}, nil
				}
			}
			if len(body) > MaxPlan {
				return Event{}, errors.New("plan is over 1 MB; trim it or split the task")
			}
			// The board sends the version it showed: an edit based on an older one would overwrite a newer, unseen plan.
			if via == "ui" && in.Version != 0 && in.Version != t.PlanVersion && body != t.Plan {
				return Event{}, fmt.Errorf("the plan changed since you opened it (now v%d); reload to see it, then edit again", t.PlanVersion)
			}
			if via != "ui" && fm != "draft" && fm != "awaiting" && fm != "superseded" {
				fm = "" // a document can't move itself past review (approved, implemented); the board and set_plan status= decide
			}
			if body == "" {
				return s.removePlan(tx, via, &t, given != t.ID)
			}
			old := t.Plan
			if status == "" && body != old {
				status = fm // a document's own status counts only when its content changed: relinking doesn't reset approval
			}
			if changed = body != t.Plan; changed && files && t.PlanPath != "" && in.Path == "" && via != "file" {
				// The new text is based on the stored copy; if the file moved on since, writing would lose that edit.
				if cur, _, err := ReadPlanFile(dir, t.PlanPath); err == nil {
					if fb, _ := ParsePlan(cur); fb != old {
						return Event{}, fmt.Errorf("%s changed in the repo since the board last read it; reload to see it, then edit again", t.PlanPath)
					}
				}
			}
			// An agent's plan must not hold diagrams that won't render. Unchanged text is checked too when no status is
			// sent: in files mode the board may already have read the agent's edit, and set_plan path= is how it hears.
			if via == "mcp" && (changed || in.Status == "") && !IsHTMLPlan(body) {
				if p, _ := validators.DiagramProblems(body); p != "" { // ponytail: heuristic lint, not mermaid's parser
					if files && linked != "" {
						return Event{}, errors.New("the plan's mermaid diagrams won't render; the board may already show this text from the file. Fix the file, then set_plan again:" + p)
					}
					return Event{}, errors.New("the plan's mermaid diagrams won't render; nothing was saved. Fix them, then set_plan again:" + p)
				}
			}
			if changed {
				t.Plan, t.PlanVersion, t.PlanFormat = body, t.PlanVersion+1, ""
				if IsHTMLPlan(body) {
					t.PlanFormat = "html"
				}
				if status == "" {
					status = "awaiting"
				}
			}
		}
		if t.Plan == "" {
			return Event{}, fmt.Errorf("%s has no plan yet; send its body first", t.ID)
		}
		if status == "" {
			status = t.PlanStatus
		}
		if !slices.Contains(PlanStatuses, status) {
			return Event{}, fmt.Errorf("plan status %q is not one of: %s", status, strings.Join(PlanStatuses, ", "))
		}
		if status == PlanApproved && via != "ui" && (changed || t.PlanStatus != PlanApproved) {
			return Event{}, errors.New("only a human can approve a plan, on the board; set status awaiting and ask the user to review it")
		}
		seen := t.PlanVersion // the version the human saw: before this call's bump
		if changed {
			seen--
		}
		if status == PlanApproved && via == "ui" && t.PlanStatus != PlanApproved && in.Version != seen {
			return Event{}, fmt.Errorf("the plan changed since you opened it (now v%d); review it again before approving", t.PlanVersion)
		}
		if via != "ui" {
			// implemented: exactly the approved version was built. implemented-deviations: an approved plan, with its
			// deviation log (a later, unreviewed version) shown as such on the board.
			if status == "implemented" && t.PlanApproved != t.PlanVersion && (changed || status != t.PlanStatus) {
				if t.PlanApproved > 0 && t.PlanStatus == "implemented-deviations" && !changed {
					return Event{}, fmt.Errorf("v%d was approved and v%d records deviations from it, so the plan stays implemented-deviations; that is its final status (ask the user to approve v%d if it should count as implemented as planned)", t.PlanApproved, t.PlanVersion, t.PlanVersion)
				}
				return Event{}, errors.New("this version of the plan was never approved; ask the user to approve it on the board, or mark it implemented-deviations if the build departed from the approved one")
			}
			if status == "implemented-deviations" && t.PlanApproved == 0 && status != t.PlanStatus {
				return Event{}, errors.New("this plan was never approved; it can't be implemented yet. Ask the user to approve it on the board")
			}
		}
		if status == PlanApproved {
			t.PlanApproved = t.PlanVersion
		}
		if files && t.PlanPath == "" && dir != "" && !IsHTMLPlan(t.Plan) {
			t.PlanPath = newPlanPath(t) // files mode: a plan without a file gets one
		}
		statusChanged := status != t.PlanStatus
		relinked := in.Path != "" && t.PlanPath != linked
		if !changed && !statusChanged && !relinked && len(add) == 0 {
			return Event{}, nil // nothing to do: no event
		}
		t.PlanStatus, t.Updated = status, time.Now().UnixMilli()
		if changed || statusChanged || relinked && !joined {
			t.PlanUpdated = t.Updated
		}
		if t.PlanID == "" {
			if t.PlanID, err = nextID(tx, s.pid, PlanPrefix(st.Prefix)); err != nil {
				return Event{}, err
			}
			add = append(add, t.ID)
		}
		if err := savePlan(tx, s.pid, t); err != nil {
			return Event{}, err
		}
		for _, id := range add {
			if err := putOnPlan(tx, s.pid, id, t.PlanID); err != nil {
				return Event{}, err
			}
		}
		if _, err := tx.Exec(`UPDATE tasks SET updated=? WHERE project=? AND plan_id=?`, t.Updated, s.pid, t.PlanID); err != nil {
			return Event{}, err
		}
		add = slices.DeleteFunc(add, func(id string) bool { return id == t.ID })
		if files && t.PlanPath != "" && dir != "" { // no checkout here: the machine with one writes it in reconcile
			var story string // the file has one story: line, the lead task's
			if err := tx.QueryRow(`SELECT story FROM tasks WHERE project=? AND plan_id=?`+leadOrder+` LIMIT 1`, s.pid, t.PlanID).Scan(&story); err != nil {
				return Event{}, err
			}
			undo = planFileUndo(dir, t.PlanPath, func() {
				err = writePlanFile(dir, t.PlanPath, t.Plan, t.PlanStatus, story, !changed || via == "file" || in.Path != "")
			})
			if err != nil {
				return Event{}, fmt.Errorf("write %s: %w", t.PlanPath, err)
			}
		}
		also := ""
		if len(add) > 0 {
			also = " · " + t.PlanID + " now also covers " + strings.Join(add, ", ")
		}
		if !changed && !statusChanged {
			return Event{Action: "linked the plan of", TaskID: t.ID, Detail: strings.TrimPrefix(t.PlanPath+also, " · ")}, nil
		}
		detail := fmt.Sprintf("v%d · %s%s", t.PlanVersion, status, also)
		if changed {
			return Event{Action: "updated the plan of", TaskID: t.ID, Detail: detail}, nil
		}
		return Event{Action: "marked the plan of", TaskID: t.ID, Detail: detail}, nil
	})
	if err != nil {
		undo()
	}
	return
}

// RefreshPlans reads every linked plan file of this project and records the ones edited in the repo as a
// new version (needing approval again). Files that are missing or unreadable keep the stored copy.
func (s *Store) RefreshPlans() {
	dir, _ := s.projectDir(s.db, s.pid)
	if dir == "" {
		return
	}
	if st, err := getSettings(s.db, s.pid); err != nil || st.Storage != StorageFiles {
		return
	}
	rows, err := s.db.Query(`SELECT id,path,body FROM plans WHERE project=? AND path<>''`, s.pid)
	if err != nil {
		return
	}
	type linked struct{ id, path, plan string }
	var ls []linked
	for rows.Next() {
		var l linked
		if rows.Scan(&l.id, &l.path, &l.plan) == nil {
			ls = append(ls, l)
		}
	}
	rows.Close()
	for _, l := range ls {
		// ponytail: mtime+size of the plan file only; an html plan's edited _assets show up on its next own edit
		fi, err := os.Stat(filepath.Join(dir, l.path))
		key := s.pid + "|" + l.id + "|" + l.path
		s.stMu.Lock()
		stamp := ""
		if err == nil {
			stamp = fmt.Sprint(fi.ModTime().UnixNano(), fi.Size())
		}
		same := err == nil && s.planMod[key] == stamp
		s.stMu.Unlock()
		if err != nil || same {
			continue
		}
		content, _, err := ReadPlanFile(dir, l.path)
		if err != nil {
			continue
		}
		if body, _ := ParsePlan(content); body != l.plan && body != "" {
			if _, err := s.SetPlan(s.me, "file", PlanInput{ID: l.id, Body: &content}); err != nil {
				log.Printf("plan file %s: %v", l.path, err)
				continue // not marked as read: the next refresh tries again
			}
		}
		s.stMu.Lock()
		s.planMod[key] = stamp
		s.stMu.Unlock()
	}
}

// linkPlanFiles gives every markdown plan without a file one (PlanDir/<id>-<title>.mdx) when the project keeps
// plans as files: plans written before files mode was switched on, imported or pulled by sync. It only creates:
// a file already at that path is left alone and its plan stays unlinked. Part of reconcile, under d.mu.
func (d *DB) linkPlanFiles(pid string) {
	dir, _ := d.projectDir(d.db, pid)
	st, err := getSettings(d.db, pid)
	if dir == "" || err != nil || st.Storage != StorageFiles {
		return
	}
	if d.writable() != nil {
		return // read-only: the plan_path links below would never reach the shared state; the writer links them
	}
	tasks, err := getTasks(d.db, pid, nil)
	if err != nil {
		return
	}
	prefixes := map[string]bool{} // ids keep the prefix they were made with when the setting changes
	addPrefix := func(p string) {
		if p != "" {
			prefixes[p], prefixes[StoryPrefix(p)] = true, true
		}
	}
	addPrefix(st.Prefix)
	for _, t := range tasks {
		addPrefix(idPrefix(t.ID))
	}
	seen := map[string]bool{} // boards from before shared plans can have two plans on one file: the first keeps its story: line
	for _, ts := range PlanTasks(tasks) {
		t := ts[0]
		if IsHTMLPlan(t.Plan) || t.PlanPath != "" && seen[t.PlanPath] {
			continue
		}
		seen[t.PlanPath] = true
		// ponytail: reads every linked plan file on each write to catch a story move or a hand edit; track the
		// story each file was written with if plan counts get large.
		if t.PlanPath != "" { // linked: its front matter shows the lead task's story (it may have moved)
			if err := setPlanFileStory(dir, t.PlanPath, t.Story, prefixes); err != nil {
				log.Printf("plan file %s: %v", t.PlanPath, err)
			}
			continue
		}
		rel := newPlanPath(t)
		if abs, _, err := planFile(dir, rel); err != nil {
			continue
		} else if _, err := os.Lstat(abs); err == nil {
			continue
		}
		if err := writePlanFile(dir, rel, t.Plan, t.PlanStatus, t.Story, false); err != nil {
			log.Printf("plan file %s: %v", rel, err)
			continue
		}
		if err := d.link(pid, t.PlanID, rel); err != nil {
			log.Printf("link %s to %s: %v", t.PlanID, rel, err)
		}
	}
}

// link records a plan's file in its own transaction, committed through the adapter so an object
// store uploads it too (d.db alone is only the in-memory copy there). Callers hold d.mu.
func (d *DB) link(pid, id, rel string) error {
	tx, err := d.begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE plans SET path=? WHERE project=? AND id=?`, rel, pid, id); err != nil {
		return err
	}
	return d.commit(tx, pid)
}
