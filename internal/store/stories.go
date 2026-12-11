package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
)

// Stories group tasks. A plan stays on its task and belongs to the task's story, so a story holds any number of
// plans (none at first). A task is in at most one story and a sub-task is always in its parent's. A story's
// status is set by people on the board; its rollup (tasks done, plans implemented) is derived and only shown.

// StoryStatuses is the status a human gives a story on the board.
var StoryStatuses = []string{"open", "in-progress", "done", "closed"}

type Story struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Status      string   `json:"status"` // one of StoryStatuses
	Labels      []string `json:"labels"`
	Created     int64    `json:"created"`
	Updated     int64    `json:"updated"`
}

type StoryInput struct {
	Title       string   `json:"title" jsonschema:"short story title: the larger piece of work its tasks and plans add up to"`
	Description string   `json:"description,omitempty" jsonschema:"markdown: the goal and scope of the story"`
	Labels      []string `json:"labels,omitempty" jsonschema:"existing label names from get_board"`
}

type StoryPatch struct {
	ID          string    `json:"id" jsonschema:"story id, e.g. KB-9"`
	Title       *string   `json:"title,omitempty" jsonschema:"short story title"`
	Description *string   `json:"description,omitempty" jsonschema:"markdown (replaces the old one)"`
	Status      *string   `json:"status,omitempty"` // board only: people set a story's status
	Labels      *[]string `json:"labels,omitempty" jsonschema:"full label list (replaces the old one)"`
}

const storyCols = `id,title,descr,status,labels,created,updated`

func scanStory(sc interface{ Scan(...any) error }) (Story, error) {
	var st Story
	var labels string
	err := sc.Scan(&st.ID, &st.Title, &st.Description, &st.Status, &labels, &st.Created, &st.Updated)
	json.Unmarshal([]byte(labels), &st.Labels)
	if st.Labels == nil {
		st.Labels = []string{}
	}
	return st, err
}

func getStories(q querier, pid string) ([]Story, error) {
	rows, err := q.Query(`SELECT `+storyCols+` FROM stories WHERE project=? ORDER BY created, id`, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Story{}
	for rows.Next() {
		st, err := scanStory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

func getStory(q querier, pid, id string) (Story, error) {
	st, err := scanStory(q.QueryRow(`SELECT `+storyCols+` FROM stories WHERE project=? AND id=?`, pid, id))
	if errors.Is(err, sql.ErrNoRows) {
		return st, fmt.Errorf("story %q not found (list_stories shows them)", id)
	}
	return st, err
}

// checkStory accepts "" (no story) or a story of the project.
func checkStory(q querier, pid, id string) error {
	if id == "" {
		return nil
	}
	_, err := getStory(q, pid, id)
	return err
}

func checkStoryStatus(st string) error {
	if !slices.Contains(StoryStatuses, st) {
		return fmt.Errorf("story status %q is not one of: %s", st, strings.Join(StoryStatuses, ", "))
	}
	return nil
}

// Stories lists the project's stories, oldest first.
func (s *Store) Stories() ([]Story, error) { return getStories(s.db, s.pid) }

func (s *Store) Story(id string) (Story, error) { return getStory(s.db, s.pid, id) }

// StoryTasks is the story's tasks in board order, sub-tasks included.
func (s *Store) StoryTasks(id string) ([]Task, error) {
	ts, err := getTasks(s.db, s.pid, false)
	return slices.DeleteFunc(ts, func(t Task) bool { return t.Story != id }), err
}

// CreateStory adds an empty story. Its id comes from the project's counter, shared with tasks.
func (s *Store) CreateStory(who, via string, in StoryInput) (st Story, err error) {
	s.pullBeforeID()
	err = s.write(who, via, func(tx *sql.Tx) (Event, error) {
		d, err := s.loadDomain(tx)
		if err != nil {
			return Event{}, err
		}
		in.Title = strings.TrimSpace(in.Title)
		if in.Title == "" {
			return Event{}, errors.New("title is required")
		}
		if in.Labels == nil {
			in.Labels = []string{}
		}
		if err := d.checkLabels(in.Labels); err != nil {
			return Event{}, err
		}
		id, err := s.nextID(tx, d.st.Prefix)
		if err != nil {
			return Event{}, err
		}
		now := time.Now().UnixMilli()
		st = Story{ID: id, Title: in.Title, Description: in.Description, Status: StoryStatuses[0], Labels: in.Labels, Created: now, Updated: now}
		return Event{Action: "created story", TaskID: st.ID, Detail: st.Title}, insertStory(tx, s.pid, st)
	})
	return
}

func insertStory(tx *sql.Tx, pid string, st Story) error {
	_, err := tx.Exec(`INSERT INTO stories(project,`+storyCols+`) VALUES (?,?,?,?,?,?,?,?)`,
		pid, st.ID, st.Title, st.Description, st.Status, jsonStr(st.Labels), st.Created, st.Updated)
	return err
}

// UpdateStory changes the fields given. Only people on the board change a story's status.
func (s *Store) UpdateStory(who, via string, p StoryPatch) (st Story, err error) {
	err = s.write(who, via, func(tx *sql.Tx) (Event, error) {
		d, err := s.loadDomain(tx)
		if err != nil {
			return Event{}, err
		}
		if st, err = getStory(tx, s.pid, p.ID); err != nil {
			return Event{}, err
		}
		var changed []string
		if p.Title != nil {
			if strings.TrimSpace(*p.Title) == "" {
				return Event{}, errors.New("title cannot be empty")
			}
			st.Title, changed = strings.TrimSpace(*p.Title), append(changed, "title")
		}
		if p.Description != nil {
			st.Description, changed = *p.Description, append(changed, "description")
		}
		if p.Labels != nil {
			if err := d.checkLabels(*p.Labels); err != nil {
				return Event{}, err
			}
			st.Labels, changed = *p.Labels, append(changed, "labels")
		}
		if p.Status != nil && *p.Status != st.Status {
			if via != "ui" {
				return Event{}, errors.New("only a human sets a story's status, on the board; its rollup of tasks and plans updates by itself")
			}
			if err := checkStoryStatus(*p.Status); err != nil {
				return Event{}, err
			}
			st.Status, changed = *p.Status, append(changed, "status → "+*p.Status)
		}
		if len(changed) == 0 {
			return Event{}, errors.New("nothing to update")
		}
		st.Updated = time.Now().UnixMilli()
		_, err = tx.Exec(`UPDATE stories SET title=?,descr=?,status=?,labels=?,updated=? WHERE project=? AND id=?`,
			st.Title, st.Description, st.Status, jsonStr(st.Labels), st.Updated, s.pid, st.ID)
		return Event{Action: "updated story", TaskID: st.ID, Detail: strings.Join(changed, ", ")}, err
	})
	return
}

// planLine describes a task's plan for a confirmation: KB-3 "title" (plan v2 approved, file …).
func planLine(t Task) string {
	l := fmt.Sprintf("%s %q (plan v%d %s", t.ID, t.Title, t.PlanVersion, t.PlanStatus)
	if t.PlanPath != "" {
		l += ", file " + t.PlanPath
	}
	return l + ")"
}

// DeleteStory deletes a story; its tasks stay and leave it. When any of them has a plan, nothing happens
// unless confirm is set (the error lists those plans): then, in the same write, the plans are removed too,
// since every plan belongs to a story. Linked plan files stay in the repo, unlinked, as when a plan is removed.
func (s *Store) DeleteStory(who, via, id string, confirm bool) error {
	return s.write(who, via, func(tx *sql.Tx) (Event, error) {
		st, err := getStory(tx, s.pid, id)
		if err != nil {
			return Event{}, err
		}
		tasks, err := getTasks(tx, s.pid, false)
		if err != nil {
			return Event{}, err
		}
		var planned []string
		n := 0
		for _, t := range tasks {
			if t.Story == id {
				n++
				if t.Plan != "" {
					planned = append(planned, planLine(t))
				}
			}
		}
		if len(planned) > 0 && !confirm {
			return Event{}, fmt.Errorf("story %s has %d plan(s), which are deleted with it (the tasks stay; plan files stay in the repo, unlinked):\n- %s\nConfirm to delete them",
				id, len(planned), strings.Join(planned, "\n- "))
		}
		now := time.Now().UnixMilli()
		if len(planned) > 0 { // as SetPlan's remove: plan_version stays, so a later plan continues the numbering
			if _, err := tx.Exec(`UPDATE tasks SET plan='',plan_status='',plan_path='',plan_approved=0,plan_updated=0,updated=? WHERE project=? AND story=? AND plan<>''`, now, s.pid, id); err != nil {
				return Event{}, err
			}
		}
		if _, err := tx.Exec(`UPDATE tasks SET story='' WHERE project=? AND story=?`, s.pid, id); err != nil {
			return Event{}, err
		}
		if _, err := tx.Exec(`DELETE FROM stories WHERE project=? AND id=?`, s.pid, id); err != nil {
			return Event{}, err
		}
		detail := fmt.Sprintf("%s (%d task(s) unlinked", st.Title, n)
		if len(planned) > 0 {
			detail += fmt.Sprintf(", %d plan(s) removed", len(planned))
		}
		return Event{Action: "deleted story", TaskID: id, Detail: detail + ")"}, nil
	})
}

// Rollup is a story's progress, derived from its tasks and their plans; it never changes the story's status.
type Rollup struct {
	Tasks, TasksDone, Plans, PlansImplemented, PlansAwaiting int
}

// StoryRollup counts the story's tasks (sub-tasks included) and plans. finished is Finished(columns).
func StoryRollup(tasks []Task, finished map[string]bool) Rollup {
	var r Rollup
	for _, t := range tasks {
		r.Tasks++
		if finished[t.Column] {
			r.TasksDone++
		}
		if t.Plan == "" && t.PlanStatus == "" {
			continue
		}
		r.Plans++
		switch t.PlanStatus {
		case "implemented", "implemented-deviations":
			r.PlansImplemented++
		case "awaiting":
			r.PlansAwaiting++
		}
	}
	return r
}

func (r Rollup) String() string {
	s := fmt.Sprintf("%d/%d tasks done · %d/%d plans implemented", r.TasksDone, r.Tasks, r.PlansImplemented, r.Plans)
	if r.PlansAwaiting > 0 {
		s += fmt.Sprintf(" · %d awaiting review", r.PlansAwaiting)
	}
	return s
}

// adoptPlans keeps "every plan has a story" true for plans written before stories, by older servers on a shared
// board, or imported: a task with a plan and no story gets its parent's story, or else a new story titled after
// its top-level task, given to that task and all its sub-tasks. Sub-tasks whose story differs from their parent's
// get the parent's. A second run finds nothing to do. It records no event. Reports whether it changed anything.
func (s *Store) adoptPlans(tx *sql.Tx) (bool, error) {
	tasks, err := getTasks(tx, s.pid, false)
	if err != nil {
		return false, err
	}
	byID := map[string]*Task{}
	for i := range tasks {
		byID[tasks[i].ID] = &tasks[i]
	}
	root := func(t *Task) *Task {
		if p, ok := byID[t.Parent]; ok {
			return p
		}
		return t
	}
	var prefix string
	changed := false
	for i := range tasks {
		t := &tasks[i]
		r := root(t)
		if t.Plan == "" || r.Story != "" {
			continue
		}
		if t.Story != "" { // a sub-task in a story under a parent that isn't: the parent joins it
			r.Story, changed = t.Story, true
			if _, err := tx.Exec(`UPDATE tasks SET story=? WHERE project=? AND id=?`, r.Story, s.pid, r.ID); err != nil {
				return false, err
			}
			continue
		}
		if prefix == "" {
			st, err := getSettings(tx, s.pid)
			if err != nil {
				return false, err
			}
			prefix = st.Prefix
		}
		id, err := s.nextID(tx, prefix)
		if err != nil {
			return false, err
		}
		now := time.Now().UnixMilli()
		if err := insertStory(tx, s.pid, Story{ID: id, Title: r.Title, Status: StoryStatuses[0], Labels: []string{}, Created: now, Updated: now}); err != nil {
			return false, err
		}
		r.Story, changed = id, true
		if _, err := tx.Exec(`UPDATE tasks SET story=? WHERE project=? AND id=?`, id, s.pid, r.ID); err != nil {
			return false, err
		}
	}
	for _, t := range tasks { // sub-tasks follow their parent (covers the new stories above too)
		if p, ok := byID[t.Parent]; ok && t.Story != p.Story {
			if _, err := tx.Exec(`UPDATE tasks SET story=? WHERE project=? AND id=?`, p.Story, s.pid, t.ID); err != nil {
				return false, err
			}
			changed = true
		}
	}
	return changed, nil
}

// needsAdopt is the cheap check reconcile runs before adoptPlans: a plan without a story, or a sub-task outside
// its parent's story.
func needsAdopt(q querier, pid string) bool {
	var n int
	q.QueryRow(`SELECT count(*) FROM tasks t WHERE t.project=? AND (t.plan<>'' AND t.story='' OR t.parent<>'' AND EXISTS
		(SELECT 1 FROM tasks p WHERE p.project=t.project AND p.id=t.parent AND p.story<>t.story))`, pid).Scan(&n)
	return n > 0
}

// adoptAll runs adoptPlans for every project that needs it, each in its own transaction committed through the
// adapter (an object store uploads it). Callers hold d.mu. A read-only server leaves it to the writer.
func (d *DB) adoptAll(pids ...string) {
	if d.writable() != nil {
		return
	}
	if pids == nil {
		ps, err := d.Projects()
		if err != nil {
			return
		}
		for _, p := range ps {
			pids = append(pids, p.ID)
		}
	}
	for _, pid := range pids {
		if !needsAdopt(d.db, pid) {
			continue
		}
		if err := d.adopt(pid); err != nil {
			log.Printf("stories (%s): give plans a story: %v", pid, err)
		}
	}
}

func (d *DB) adopt(pid string) error {
	tx, err := d.begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := (&Store{DB: d, pid: pid}).adoptPlans(tx); err != nil {
		return err
	}
	return d.commit(tx, pid)
}
