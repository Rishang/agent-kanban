package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Stories group tasks. Stories are optional. A story's plans are those of its tasks, so it holds any number of them (none at first). A task is in at most one story and a sub-task is always in its parent's. A story's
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
	ID          string    `json:"id" jsonschema:"story id, e.g. KBS-9"`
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

// getStories loads the project's stories, oldest first, each with its comments from cm (from commentsByItem;
// nil leaves Comments empty).
func getStories(q querier, pid string, cm map[string][]Comment) ([]Story, error) {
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
		st.Comments = commentsOf(cm, st.ID, "")
		out = append(out, st)
	}
	return out, rows.Err()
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
	st.Comments, err = itemComments(q, pid, id, "")
	return st, err
}

// checkStory accepts "" (no story) or a story of the project.
func checkStory(q querier, pid, id string) error {
	if id == "" {
		return nil
	}
	var x int
	if q.QueryRow(`SELECT 1 FROM stories WHERE project=? AND id=?`, pid, id).Scan(&x) != nil {
		return fmt.Errorf("story %q not found (list_stories shows them)", id)
	}
	return nil
}

func checkStoryStatus(st string) error {
	if !slices.Contains(StoryStatuses, st) {
		return fmt.Errorf("story status %q is not one of: %s", st, strings.Join(StoryStatuses, ", "))
	}
	return nil
}

// Stories lists the project's stories, oldest first.
func (s *Store) Stories() ([]Story, error) { return getStories(s.db, s.pid, nil) }

func (s *Store) Story(id string) (Story, error) { return getStory(s.db, s.pid, id) }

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
		id, err := nextID(tx, s.pid, StoryPrefix(d.st.Prefix))
		if err != nil {
			return Event{}, err
		}
		now := time.Now().UnixMilli()
		st = Story{ID: id, Title: in.Title, Description: in.Description, Status: storyOpen, Labels: in.Labels, Comments: []Comment{}, Created: now, Updated: now}
		return Event{Action: "created story", TaskID: st.ID, Detail: st.Title}, insertStory(tx, s.pid, st)
	})
	return
}

// StoryPrefix is the id prefix of a project's stories: KBS for KB, so KBS-9 reads as a story. The number comes from the
// tasks' counter, so it alone still names one item. Stories made before this keep their KB-9.
func StoryPrefix(prefix string) string { return prefix + "S" }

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

// DeleteStory deletes a story and its comments; its tasks stay, with their plans, and leave it. Reconcile then
// drops the story: line from their linked plan files. Agents (via other than "ui") may not delete a story that
// holds a human-only task.
func (s *Store) DeleteStory(who, via, id string) error {
	return s.write(who, via, func(tx *sql.Tx) (Event, error) {
		st, err := getStory(tx, s.pid, id)
		if err != nil {
			return Event{}, err
		}
		human, err := humanTasks(tx, s.pid, `story=?`, id)
		if err != nil {
			return Event{}, err
		}
		if via != "ui" && len(human) > 0 { // deleting the story changes them: not an agent's call
			return Event{}, fmt.Errorf("story %s holds human-only task(s) %s, which agents don't change; ask the user to delete it on the board", id, strings.Join(human, ", "))
		}
		res, err := tx.Exec(`UPDATE tasks SET story='' WHERE project=? AND story=?`, s.pid, id)
		if err != nil {
			return Event{}, err
		}
		n, _ := res.RowsAffected()
		if _, err := tx.Exec(`DELETE FROM stories WHERE project=? AND id=?`, s.pid, id); err != nil {
			return Event{}, err
		}
		if res, err = tx.Exec(`DELETE FROM comments WHERE project=? AND task_id=?`, s.pid, id); err != nil {
			return Event{}, err
		}
		detail := fmt.Sprintf("%s (%d task(s) unlinked", st.Title, n)
		if c, _ := res.RowsAffected(); c > 0 {
			detail += fmt.Sprintf(", %d comment(s) deleted", c)
		}
		return Event{Action: "deleted story", TaskID: id, Detail: detail + ")"}, nil
	})
}

// Rollup is a story's progress, derived from its tasks and their plans; it never changes the story's status.
type Rollup struct {
	Tasks            int `json:"tasks"`
	TasksDone        int `json:"tasksDone"`
	Plans            int `json:"plans"`
	PlansImplemented int `json:"plansImplemented"`
	PlansAwaiting    int `json:"plansAwaiting"`
}

// StoryRollup counts the story's tasks (sub-tasks included) and their live plans (superseded ones left out),
// a plan several of them share once.
// finished is Finished(columns).
func StoryRollup(tasks []Task, finished map[string]bool) Rollup {
	var r Rollup
	counted := map[string]bool{}
	for _, t := range tasks {
		r.Tasks++
		if finished[t.Column] {
			r.TasksDone++
		}
		if t.PlanStatus == "" || t.PlanStatus == "superseded" { // no live plan on this task
			continue
		}
		if t.PlanID != "" && counted[t.PlanID] {
			continue
		}
		counted[t.PlanID] = true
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
