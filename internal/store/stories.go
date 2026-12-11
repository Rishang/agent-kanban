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
var StoryStatuses = []string{storyOpen, "in-progress", "done", "closed"}

// storyOpen is a new story's status.
const storyOpen = "open"

type Story struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Status      string    `json:"status"` // one of StoryStatuses
	Labels      []string  `json:"labels"`
	Created     int64     `json:"created"`
	Updated     int64     `json:"updated"`
	Comments    []Comment `json:"comments"`           // loaded only where asked for (getStories comments, getStory)
	Progress    *Rollup   `json:"progress,omitempty"` // Board only: derived from its tasks, so the UI needn't count again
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
	Status      *string   `json:"status,omitempty" jsonschema:"not for agents: a human sets a story's status on the board"`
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
	st.Comments = []Comment{}
	return st, err
}

// getStories loads the project's stories, oldest first; Comments stays empty unless comments is set.
func getStories(q querier, pid string, comments bool) ([]Story, error) {
	rows, err := q.Query(`SELECT `+storyCols+` FROM stories WHERE project=? ORDER BY created, id`, pid)
	if err != nil {
		return nil, err
	}
	out := []Story{}
	for rows.Next() {
		st, err := scanStory(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, st)
	}
	rows.Close()
	if !comments || len(out) == 0 {
		return out, rows.Err()
	}
	cm, err := commentsByItem(q, pid)
	if err != nil {
		return nil, err
	}
	for i, st := range out {
		if cs := cm[st.ID]; cs != nil {
			out[i].Comments = cs
		}
	}
	return out, nil
}

// getStory loads one story with its comments.
func getStory(q querier, pid, id string) (Story, error) {
	st, err := scanStory(q.QueryRow(`SELECT `+storyCols+` FROM stories WHERE project=? AND id=?`, pid, id))
	if errors.Is(err, sql.ErrNoRows) {
		return st, fmt.Errorf("story %q not found (list_stories shows them)", id)
	}
	if err != nil {
		return st, err
	}
	st.Comments, err = itemComments(q, pid, id)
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
func (s *Store) Stories() ([]Story, error) { return getStories(s.db, s.pid, false) }

func (s *Store) Story(id string) (Story, error) { return getStory(s.db, s.pid, id) }

// StoryTasks is the story's tasks in board order, sub-tasks included.
func (s *Store) StoryTasks(id string) ([]Task, error) {
	ts, err := getTasks(s.db, s.pid, false)
	return ByStory(ts)[id], err
}

// ByStory groups tasks by their story, keeping their order; tasks without one are left out.
func ByStory(tasks []Task) map[string][]Task {
	m := map[string][]Task{}
	for _, t := range tasks {
		if t.Story != "" {
			m[t.Story] = append(m[t.Story], t)
		}
	}
	return m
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
		st = Story{ID: id, Title: in.Title, Description: in.Description, Status: storyOpen, Labels: in.Labels, Comments: []Comment{}, Created: now, Updated: now}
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

// DeleteStory deletes a story; its tasks stay and leave it. Every plan belongs to a story, so the plans of its tasks
// go too, in the same write, but only the ones the caller confirmed: confirmed lists the ids of the planned tasks
// the person was shown. If the story's planned tasks are not exactly those (none confirmed yet, or a plan came or
// went since), nothing changes and the error lists them as they are now. Linked plan files stay in the repo, unlinked, without their story: line.
// Agents (via other than "ui") may not delete a story that holds a human-only task.
func (s *Store) DeleteStory(who, via, id string, confirmed []string) error {
	var files []string // linked plan files, unlinked by the delete
	err := s.write(who, via, func(tx *sql.Tx) (Event, error) {
		files = nil // a retried write starts over
		st, err := getStory(tx, s.pid, id)
		if err != nil {
			return Event{}, err
		}
		tasks, err := getTasks(tx, s.pid, false)
		if err != nil {
			return Event{}, err
		}
		var planned, ids, human []string
		n := 0
		for _, t := range tasks {
			if t.Story == id {
				n++
				if t.Human {
					human = append(human, t.ID)
				}
				if t.Plan != "" {
					planned, ids = append(planned, planLine(t)), append(ids, t.ID)
				}
				if t.PlanPath != "" {
					files = append(files, t.PlanPath)
				}
			}
		}
		if via != "ui" && len(human) > 0 { // deleting the story changes them (and may remove their plans): not an agent's call
			return Event{}, fmt.Errorf("story %s holds human-only task(s) %s, which agents don't change; ask the user to delete it on the board", id, strings.Join(human, ", "))
		}
		if !sameSet(ids, confirmed) {
			return Event{}, fmt.Errorf("story %s has %d plan(s), which are deleted with it (the tasks stay; plan files stay in the repo, unlinked):\n- %s\nIf the user agrees, repeat with confirm=%s",
				id, len(planned), strings.Join(planned, "\n- "), jsonStr(ids))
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
		if _, err := tx.Exec(`DELETE FROM comments WHERE project=? AND task_id=?`, s.pid, id); err != nil {
			return Event{}, err
		}
		detail := fmt.Sprintf("%s (%d task(s) unlinked", st.Title, n)
		if len(planned) > 0 {
			detail += fmt.Sprintf(", %d plan(s) removed", len(planned))
		}
		return Event{Action: "deleted story", TaskID: id, Detail: detail + ")"}, nil
	})
	if err != nil || len(files) == 0 {
		return err
	}
	// The files stay in the repo but no longer belong to a story: drop the story: line naming the deleted one.
	if dir, _ := s.projectDir(s.db, s.pid); dir != "" {
		for _, rel := range files {
			if err := setPlanFileStory(dir, rel, ""); err != nil {
				log.Printf("story %s: unlink %s: %v", id, rel, err)
			}
		}
	}
	return nil
}

// sameSet reports whether a and b hold the same strings, in any order.
func sameSet(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// Rollup is a story's progress, derived from its tasks and their plans; it never changes the story's status.
type Rollup struct {
	Tasks            int `json:"tasks"`
	TasksDone        int `json:"tasksDone"`
	Plans            int `json:"plans"`
	PlansImplemented int `json:"plansImplemented"`
	PlansAwaiting    int `json:"plansAwaiting"`
}

// StoryRollup counts the story's tasks (sub-tasks included) and plans. finished is Finished(columns).
func StoryRollup(tasks []Task, finished map[string]bool) Rollup {
	var r Rollup
	for _, t := range tasks {
		r.Tasks++
		if finished[t.Column] {
			r.TasksDone++
		}
		if t.PlanStatus == "" { // every plan has a status; the board blanks an html plan's body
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
	changed := false
	setStory := func(t *Task, story string) error {
		t.Story, changed = story, true
		_, err := tx.Exec(`UPDATE tasks SET story=? WHERE project=? AND id=?`, story, s.pid, t.ID)
		return err
	}
	var prefix string
	for i := range tasks {
		t := &tasks[i]
		r := t
		if p, ok := byID[t.Parent]; ok {
			r = p
		}
		if t.Plan == "" || r.Story != "" {
			continue
		}
		story := t.Story // a sub-task in a story under a parent that isn't: the parent joins it
		if story == "" {
			if prefix == "" {
				st, err := getSettings(tx, s.pid)
				if err != nil {
					return false, err
				}
				prefix = st.Prefix
			}
			if story, err = s.nextID(tx, prefix); err != nil {
				return false, err
			}
			now := time.Now().UnixMilli()
			if err := insertStory(tx, s.pid, Story{ID: story, Title: r.Title, Status: storyOpen, Labels: []string{}, Created: now, Updated: now}); err != nil {
				return false, err
			}
		}
		if err := setStory(r, story); err != nil {
			return false, err
		}
	}
	for i := range tasks { // sub-tasks follow their parent (covers the stories above too)
		if p, ok := byID[tasks[i].Parent]; ok && tasks[i].Story != p.Story {
			if err := setStory(&tasks[i], p.Story); err != nil {
				return false, err
			}
		}
	}
	return changed, nil
}

// needsAdopt is the cheap check reconcile runs before adoptPlans: a plan without a story, or a sub-task outside
// its parent's story. A failed query says no: the next reconcile asks again.
// ponytail: one indexed count per write; keep a dirty flag per project if writes ever get hot.
func needsAdopt(q querier, pid string) bool {
	var n int
	err := q.QueryRow(`SELECT count(*) FROM tasks t WHERE t.project=? AND (t.plan<>'' AND t.story='' OR t.parent<>'' AND EXISTS
		(SELECT 1 FROM tasks p WHERE p.project=t.project AND p.id=t.parent AND p.story<>t.story))`, pid).Scan(&n)
	if err != nil {
		log.Printf("stories (%s): %v", pid, err)
	}
	return n > 0
}

// adoptAll runs adoptPlans for each project in pids (every project when none are given) that needs it, and
// returns the ones it changed. Callers hold d.mu, so it can't go through DB.write; like write it retries a
// transaction another Postgres server won. A read-only server leaves it to the writer.
func (d *DB) adoptAll(pids ...string) (changed []string) {
	if d.writable() != nil {
		return nil
	}
	if pids == nil {
		ps, err := d.Projects()
		if err != nil {
			return nil
		}
		for _, p := range ps {
			pids = append(pids, p.ID)
		}
	}
	for _, pid := range pids {
		if !needsAdopt(d.db, pid) {
			continue
		}
		if err := retry(func() error { return d.adopt(pid) }); err != nil {
			log.Printf("stories (%s): give plans a story: %v (retried on the next write)", pid, err)
			continue
		}
		changed = append(changed, pid)
	}
	return changed
}

// adopt runs adoptPlans for one project in its own transaction.
func (d *DB) adopt(pid string) error {
	return d.inTx(pid, func(tx *sql.Tx) error {
		_, err := (&Store{DB: d, pid: pid}).adoptPlans(tx)
		return err
	})
}
