package store

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

var Priorities = []string{"urgent", "high", "medium", "low"}

// Perms an agent may be granted; keys match Settings.Perms.
var PermNames = map[string]string{
	"create": "create tasks and stories", "edit": "edit tasks and stories", "move": "move tasks between columns",
	"finish": "move tasks to the done column", "close": "close tasks (won't do)", "comment": "comment", "delete": "delete tasks and stories",
}

type Settings struct {
	Board           string          `json:"board"` // the project name (stored in projects, mirrored here for the UI)
	Prefix          string          `json:"prefix"`
	DefaultCol      string          `json:"defaultCol"`
	DefaultAssignee string          `json:"defaultAssignee"`
	ArchiveDays     int             `json:"archiveDays"`
	Storage         string          `json:"storage"` // where plans and tickets live besides the board's database: "", StorageFiles or StorageSupabase
	Me              string          `json:"me"`      // per process (OS user), never stored: synced machines differ
	Perms           map[string]bool `json:"perms"`

	legacy   legacyStorage // as read, written back while Storage still matches it (see MarshalJSON)
	oldMixed bool          // saved by an older build with plans on Supabase and tickets as files; loaded as Files
}

// legacyStorage is the storage choice as builds before Storage saved it, as two settings.
type legacyStorage struct {
	Plan   string `json:"planStorage,omitempty"`
	Ticket string `json:"ticketStorage,omitempty"`
}

// UnmarshalJSON reads settings saved before plans and tickets shared one Storage choice, or by such a build
// on a synced machine (it drops `storage` when it saves). Files wins if either asked for it: it only adds
// files to the repo, where picking SQLite or Supabase would delete the generated ticket files.
func (st *Settings) UnmarshalJSON(b []byte) error {
	type plain Settings
	var v struct {
		plain
		legacyStorage
		Storage *string `json:"storage"` // nil: not saved by a build with Storage (an explicit "" is SQLite)
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*st = Settings(v.plain)
	st.legacy = v.legacyStorage
	if v.Storage != nil {
		st.Storage = *v.Storage
	} else {
		st.Storage = v.fromLegacy()
		st.oldMixed = v.Plan == StorageSupabase && v.Ticket == StorageFiles
	}
	return nil
}

func (l legacyStorage) fromLegacy() string {
	if l.Plan == StorageFiles || l.Ticket == StorageFiles {
		return StorageFiles
	}
	return l.Plan
}

// MarshalJSON also writes the two old settings, so builds before Storage on synced machines keep the same mode.
// ponytail: drop legacyStorage once every synced machine runs a build with Storage.
func (st Settings) MarshalJSON() ([]byte, error) {
	type plain Settings
	old := st.legacy // unchanged since read: older builds keep their two separate choices
	if old.fromLegacy() != st.Storage {
		old = legacyStorage{Plan: st.Storage}
		if st.Storage == StorageFiles {
			old.Ticket = StorageFiles
		}
	}
	return json.Marshal(struct {
		plain
		legacyStorage
	}{plain(st), old})
}

type Column struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
	WIP   int    `json:"wip,omitempty"`
	Role  string `json:"role"` // "", RoleDone or RoleClosed
}

// Column roles. Done holds finished work; closed holds tasks that won't be done. Both count as finished.
const (
	RoleDone   = "done"
	RoleClosed = "closed"
)

// DoneColumn is the column with the done role, else the last column that isn't closed (boards from before roles).
func DoneColumn(cols []Column) (Column, bool) {
	for _, c := range cols {
		if c.Role == RoleDone {
			return c, true
		}
	}
	for i := len(cols) - 1; i >= 0; i-- {
		if cols[i].Role != RoleClosed {
			return cols[i], true
		}
	}
	return Column{}, false
}

// ClosedColumn is the column with the closed role, if the board has one.
func ClosedColumn(cols []Column) (Column, bool) {
	for _, c := range cols {
		if c.Role == RoleClosed {
			return c, true
		}
	}
	return Column{}, false
}

// StartColumn is the first column that is neither done nor closed: where new work lands by default.
func StartColumn(cols []Column) (Column, bool) {
	fin := Finished(cols)
	for _, c := range cols {
		if !fin[c.ID] {
			return c, true
		}
	}
	return Column{}, false
}

// Finished is the set of column ids whose tasks are no longer open: the done column and the closed column.
func Finished(cols []Column) map[string]bool {
	m := map[string]bool{}
	if c, ok := DoneColumn(cols); ok {
		m[c.ID] = true
	}
	if c, ok := ClosedColumn(cols); ok {
		m[c.ID] = true
	}
	return m
}

type Member struct {
	Name  string `json:"name"`
	Color string `json:"color"`
	Agent bool   `json:"agent,omitempty"`
	Icon  string `json:"icon,omitempty"` // UI glyph key (user, bot, claude, codex, …); empty = by name
}

type Label struct {
	Name  string `json:"name"`
	Color string `json:"color"`
	Tasks int    `json:"tasks"`
}

type Check struct {
	Text string `json:"text"`
	Done bool   `json:"done"`
}

type Task struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Description  string    `json:"description"`
	Column       string    `json:"column"`
	Priority     string    `json:"priority"`
	Assignee     string    `json:"assignee,omitempty"`
	Due          string    `json:"due,omitempty"`
	Link         string    `json:"link,omitempty"`
	Human        bool      `json:"human,omitempty"`
	Parent       string    `json:"parent,omitempty"`     // parent task id; sub-tasks are one level deep
	BlockedBy    []string  `json:"blockedBy,omitempty"`  // tasks this one waits for (see OpenBlockers)
	Story        string    `json:"story,omitempty"`      // optional story id; a sub-task has its parent's
	PlanID       string    `json:"planId,omitempty"`     // the plan the task is on, e.g. KBP-7; the Plan fields are that plan's, the same on every task on it
	Plan         string    `json:"plan,omitempty"`       // implementation plan, markdown (see SetPlan)
	PlanStatus   string    `json:"planStatus,omitempty"` // one of PlanStatuses
	PlanVersion  int       `json:"planVersion,omitempty"`
	PlanFormat   string    `json:"planFormat,omitempty"`   // "html" for an html-plan-report page, "" for markdown
	PlanPath     string    `json:"planPath,omitempty"`     // the linked file, relative to the project folder (storage = files)
	PlanApproved int       `json:"planApproved,omitempty"` // the version a human last approved, 0 = never
	PlanUpdated  int64     `json:"planUpdated,omitempty"`  // unix ms of the plan's last change (new version or status), 0 = no plan
	StepOf       string    `json:"stepOf,omitempty"`       // the plan an agent added this sub-task for; it is that plan's until the plan is gone or a human moves the sub-task
	PlanStep     bool      `json:"planStep,omitempty"`     // Board only: deleted with the plan it is a step of (see PlanSteps)
	RemovedSteps []string  `json:"-"`                      // SetPlan only: the steps deleted with the plan it removed
	Labels       []string  `json:"labels"`
	Checklist    []Check   `json:"checklist"`
	Comments     []Comment `json:"comments"`
	Pos          float64   `json:"pos"`
	Created      int64     `json:"created"`
	Updated      int64     `json:"updated"`
}

type Event struct {
	ID     int64  `json:"id"`
	T      int64  `json:"t"`
	Who    string `json:"who"`
	Via    string `json:"via"`
	Action string `json:"action"`
	TaskID string `json:"taskId,omitempty"`
	Detail string `json:"detail,omitempty"`
	// Live-only (SSE), not stored in events: a new comment's id and full text.
	CommentID int64  `json:"commentId,omitempty"`
	Text      string `json:"text,omitempty"`
	Quote     string `json:"quote,omitempty"` // the plan passage a comment is anchored to
	// AlsoOn is the other tasks that show the comment: those sharing the plan it is on (live-only too).
	AlsoOn []string `json:"alsoOn,omitempty"`
	// everywhere: the write changed more projects than the event's own, so all of them are committed.
	everywhere bool
}

type Board struct {
	Project    Project          `json:"project"`
	Settings   Settings         `json:"settings"`
	Columns    []Column         `json:"columns"`
	Members    []Member         `json:"members"`
	Labels     []Label          `json:"labels"`
	Priorities []string         `json:"priorities"`
	Statuses   []string         `json:"storyStatuses"` // a story's possible statuses (StoryStatuses)
	Stories    []Story          `json:"stories"`
	Tasks      []Task           `json:"tasks"`
	Events     []Event          `json:"events"`
	Seen       map[string]int64 `json:"seen"` // agent -> last MCP call (unix ms)
	DB         string           `json:"db"`
	Sync       *SyncStatus      `json:"sync,omitempty"`
	Supabase   string           `json:"supabase,omitempty"` // what the Supabase mirror still needs ("" when it is set up)
}

// Inputs shared by the web API and MCP tools.
type TaskInput struct {
	Title       string   `json:"title" jsonschema:"short task title"`
	Column      string   `json:"column,omitempty" jsonschema:"column id or name from get_board; defaults to the board's default column"`
	Description string   `json:"description,omitempty" jsonschema:"markdown body"`
	Priority    string   `json:"priority,omitempty" jsonschema:"one of urgent, high, medium, low (default medium)"`
	Assignee    string   `json:"assignee,omitempty" jsonschema:"member name from get_board"`
	Due         string   `json:"due,omitempty" jsonschema:"due date YYYY-MM-DD"`
	Link        string   `json:"link,omitempty" jsonschema:"related http(s) URL: PR, issue, doc"`
	Human       bool     `json:"-"` // humans only: set via the UI's set_human op
	Labels      []string `json:"labels,omitempty" jsonschema:"existing label names from get_board"`
	Checklist   []string `json:"checklist,omitempty" jsonschema:"checklist item texts"`
	Parent      string   `json:"parent,omitempty" jsonschema:"parent task id to create this as its sub-task (one level: the parent can't be a sub-task)"`
	BlockedBy   []string `json:"blocked_by,omitempty" jsonschema:"ids of the tasks this one waits for: they must be finished before it can start"`
	Story       string   `json:"story,omitempty" jsonschema:"story id to put the task in (list_stories); a sub-task always gets its parent's story"`
}

type TaskPatch struct {
	ID          string    `json:"id" jsonschema:"task id, e.g. KB-12"`
	Title       *string   `json:"title,omitempty" jsonschema:"short task title"`
	Description *string   `json:"description,omitempty" jsonschema:"markdown body (replaces the old one)"`
	Priority    *string   `json:"priority,omitempty" jsonschema:"urgent, high, medium or low"`
	Assignee    *string   `json:"assignee,omitempty" jsonschema:"member name, or empty string to unassign"`
	Due         *string   `json:"due,omitempty" jsonschema:"YYYY-MM-DD, or empty string to clear"`
	Link        *string   `json:"link,omitempty" jsonschema:"related http(s) URL, or empty string to clear"`
	Human       *bool     `json:"-"` // humans only: set via the UI's set_human op
	Labels      *[]string `json:"labels,omitempty" jsonschema:"full label list (replaces the old one)"`
	Checklist   *[]Check  `json:"checklist,omitempty" jsonschema:"full checklist (replaces the old one)"`
	Parent      *string   `json:"parent,omitempty" jsonschema:"parent task id to make this a sub-task, or empty string to make it top-level"`
	BlockedBy   *[]string `json:"blocked_by,omitempty" jsonschema:"ids of the tasks this one waits for (replaces the old list; empty clears it)"`
	Story       *string   `json:"story,omitempty" jsonschema:"story id to move the task (and its sub-tasks) to, or empty string to take it out of its story"`
	// For callers that decide from the task's current state: both run inside the write, so two agents can't both act
	// on the same old state.
	EditChecklist func([]Check) ([]Check, error) `json:"-"` // changes the checklist as it is now
	Claim         bool                           `json:"-"` // refuse when the task is assigned to someone other than Assignee
}

type MoveInput struct {
	ID     string `json:"id" jsonschema:"task id"`
	Column string `json:"column" jsonschema:"target column id or name"`
	Before string `json:"before,omitempty" jsonschema:"place before this task id; omit to append at the bottom"`
}

type RenameInput struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Store is one project's board inside the shared DB.
type Store struct {
	*DB
	pid string
}

func (s *Store) ProjectID() string { return s.pid }

// ---------- reads ----------

type querier interface {
	Exec(string, ...any) (sql.Result, error)
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

func getSettings(q querier, pid string) (Settings, error) {
	var raw string
	var st Settings
	if err := q.QueryRow(`SELECT value FROM meta WHERE key=?`, "settings:"+pid).Scan(&raw); err != nil {
		return st, err
	}
	err := json.Unmarshal([]byte(raw), &st)
	if st.Perms == nil {
		st.Perms = map[string]bool{}
	}
	if q.QueryRow(`SELECT name FROM projects WHERE id=?`, pid).Scan(&st.Board) != nil {
		st.Board = pid
	}
	return st, err
}

func getColumns(q querier, pid string) ([]Column, error) {
	rows, err := q.Query(`SELECT id,name,color,wip,role FROM columns WHERE project=? ORDER BY pos`, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Column
	for rows.Next() {
		var c Column
		if err := rows.Scan(&c.ID, &c.Name, &c.Color, &c.WIP, &c.Role); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func getMembers(q querier) ([]Member, error) {
	rows, err := q.Query(`SELECT name,color,agent,icon FROM members ORDER BY pos, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Member
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.Name, &m.Color, &m.Agent, &m.Icon); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func getLabels(q querier, pid string, tasks []Task) ([]Label, error) {
	rows, err := q.Query(`SELECT name,color FROM labels WHERE project=? ORDER BY pos, name`, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Label
	for rows.Next() {
		var l Label
		if err := rows.Scan(&l.Name, &l.Color); err != nil {
			return nil, err
		}
		for _, t := range tasks {
			if slices.Contains(t.Labels, l.Name) {
				l.Tasks++
			}
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// taskSelect reads tasks for scanTask, each with the plan it is on.
const taskSelect = `SELECT t.id,t.title,t.descr,t.col,t.priority,t.assignee,t.due,t.labels,t.checklist,t.pos,t.created,t.updated,t.link,t.human,t.parent,t.story,t.step_of,t.blocked_by,
	coalesce(p.id,''),coalesce(p.body,''),coalesce(p.status,''),coalesce(p.version,t.plan_version),coalesce(p.path,''),coalesce(p.approved,0),coalesce(p.updated,0)
	FROM tasks t LEFT JOIN plans p ON p.project=t.project AND p.id=t.plan_id `

func scanTask(sc interface{ Scan(...any) error }) (Task, error) {
	var t Task
	var labels, checklist, blockers string
	err := sc.Scan(&t.ID, &t.Title, &t.Description, &t.Column, &t.Priority, &t.Assignee, &t.Due, &labels, &checklist, &t.Pos, &t.Created, &t.Updated, &t.Link, &t.Human, &t.Parent, &t.Story, &t.StepOf, &blockers,
		&t.PlanID, &t.Plan, &t.PlanStatus, &t.PlanVersion, &t.PlanPath, &t.PlanApproved, &t.PlanUpdated)
	if err != nil {
		return t, err
	}
	json.Unmarshal([]byte(labels), &t.Labels)
	json.Unmarshal([]byte(checklist), &t.Checklist)
	json.Unmarshal([]byte(blockers), &t.BlockedBy)
	if t.Labels == nil {
		t.Labels = []string{}
	}
	if t.Checklist == nil {
		t.Checklist = []Check{}
	}
	t.Comments = []Comment{}
	if IsHTMLPlan(t.Plan) {
		t.PlanFormat = "html"
	}
	return t, nil
}

// getTasks loads the project's tasks in position order, each with its comments from cm (from commentsByItem;
// nil leaves Comments empty).
func getTasks(q querier, pid string, cm map[string][]Comment) ([]Task, error) {
	rows, err := q.Query(taskSelect+`WHERE t.project=? ORDER BY t.pos`, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Task{} // never null in JSON: the UI maps over it
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		t.Comments = commentsOf(cm, t.ID, t.PlanID)
		out = append(out, t)
	}
	return out, rows.Err()
}

func getTask(q querier, pid, id string) (Task, error) {
	t, err := scanTask(q.QueryRow(taskSelect+`WHERE t.project=? AND t.id=?`, pid, id))
	if errors.Is(err, sql.ErrNoRows) {
		if lead, err := planTask(q, pid, id); err == nil && lead != id {
			return t, fmt.Errorf("%s is a plan, not a task; it covers %s (get_plan shows it)", id, lead)
		}
		return t, fmt.Errorf("task %q not found", id)
	}
	if err != nil {
		return t, err
	}
	t.Comments, err = itemComments(q, pid, id, t.PlanID)
	return t, err
}

// taskLabels loads only each task's id and labels (for label counts and renames).
func taskLabels(q querier, pid string) ([]Task, error) {
	rows, err := q.Query(`SELECT id,labels FROM tasks WHERE project=? ORDER BY pos`, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		var t Task
		var labels string
		if err := rows.Scan(&t.ID, &labels); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(labels), &t.Labels)
		out = append(out, t)
	}
	return out, rows.Err()
}

// Board is everything the UI shows for this project.
func (s *Store) Board() (Board, error) { return s.board(true) }

// Meta is Board without tasks, events, seen and sync (label counts are still filled):
// what MCP needs to describe the board and check permissions, without reading every task and comment.
func (s *Store) Meta() (Board, error) { return s.board(false) }

func (s *Store) board(full bool) (Board, error) {
	var b Board
	var err error
	if err = s.db.QueryRow(`SELECT id,name,dir,created FROM projects WHERE id=?`, s.pid).Scan(&b.Project.ID, &b.Project.Name, &b.Project.Dir, &b.Project.Created); err != nil {
		return b, fmt.Errorf("project %q: %w", s.pid, err)
	}
	if b.Settings, err = getSettings(s.db, s.pid); err != nil {
		return b, err
	}
	b.Settings.Me = s.me
	if b.Columns, err = getColumns(s.db, s.pid); err != nil {
		return b, err
	}
	if b.Members, err = getMembers(s.db); err != nil {
		return b, err
	}
	b.Priorities, b.Statuses, b.DB = Priorities, StoryStatuses, s.path
	if !full {
		ts, err := taskLabels(s.db, s.pid)
		if err != nil {
			return b, err
		}
		b.Labels, err = getLabels(s.db, s.pid, ts)
		return b, err
	}
	s.RefreshPlans() // pick up plan files edited in the repo before showing them
	// every comment, read once for both tasks and stories
	cm, err := commentsByItem(s.db, s.pid)
	if err != nil {
		return b, err
	}
	if b.Tasks, err = getTasks(s.db, s.pid, cm); err != nil {
		return b, err
	}
	if b.Stories, err = getStories(s.db, s.pid, cm); err != nil {
		return b, err
	}
	step := map[string]bool{}
	for _, ks := range PlanSteps(b.Columns, b.Settings, b.Tasks) {
		for _, k := range ks {
			step[k.ID] = true
		}
	}
	for i := range b.Tasks {
		b.Tasks[i].PlanStep = step[b.Tasks[i].ID]
	}
	grouped, fin := ByStory(b.Tasks), Finished(b.Columns)
	for i := range b.Stories {
		r := StoryRollup(grouped[b.Stories[i].ID], fin)
		b.Stories[i].Progress = &r
	}
	if b.Labels, err = getLabels(s.db, s.pid, b.Tasks); err != nil {
		return b, err
	}
	if b.Events, err = s.Events(60); err != nil {
		return b, err
	}
	b.Seen, b.Sync = s.seenCopy(), s.syncStatus()
	if _, err := supabaseConfig(); err != nil {
		b.Supabase = err.Error()
	}
	return b, nil
}

// Tasks returns the tasks in board order without comments (Comments is empty); see CommentCounts.
func (s *Store) Tasks() ([]Task, error) { return getTasks(s.db, s.pid, nil) }

// CommentCounts maps task id to its number of comments, those on its plan included.
func (s *Store) CommentCounts() (map[string]int, error) {
	rows, err := s.db.Query(`SELECT task_id,count(*) FROM comments WHERE project=? GROUP BY task_id`, s.pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	on, err := s.db.Query(`SELECT id,plan_id FROM tasks WHERE project=? AND plan_id<>''`, s.pid)
	if err != nil {
		return nil, err
	}
	defer on.Close()
	for on.Next() {
		var id, plan string
		if err := on.Scan(&id, &plan); err != nil {
			return nil, err
		}
		if n := out[plan]; n > 0 {
			out[id] += n
		}
	}
	return out, on.Err()
}

// Counts returns how many tasks are open (not done or closed) and in total.
func (s *Store) Counts() (open, total int, err error) {
	cols, err := getColumns(s.db, s.pid)
	if err != nil {
		return 0, 0, err
	}
	fin := Finished(cols)
	rows, err := s.db.Query(`SELECT col,count(*) FROM tasks WHERE project=? GROUP BY col`, s.pid)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var col string
		var n int
		if err := rows.Scan(&col, &n); err != nil {
			return 0, 0, err
		}
		total += n
		if !fin[col] {
			open += n
		}
	}
	return open, total, rows.Err()
}

func (s *Store) Task(id string) (Task, error) { return getTask(s.db, s.pid, id) }

func (s *Store) Events(limit int) ([]Event, error) {
	rows, err := s.db.Query(`SELECT id,t,who,via,action,task_id,detail FROM events WHERE project=? ORDER BY id DESC LIMIT ?`, s.pid, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.T, &e.Who, &e.Via, &e.Action, &e.TaskID, &e.Detail); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Archived reports whether a task is hidden by the auto-archive setting (finished = Finished(columns)).
func Archived(t Task, st Settings, finished map[string]bool) bool {
	return st.ArchiveDays > 0 && finished[t.Column] && time.Since(time.UnixMilli(t.Updated)) > time.Duration(st.ArchiveDays)*24*time.Hour
}

// ---------- writes ----------

// write runs fn in a transaction for this project, records its event and broadcasts it.
func (s *Store) write(who, via string, fn func(tx *sql.Tx) (Event, error)) error {
	return s.DB.write(func(tx *sql.Tx) (string, Event, error) {
		if err := adoptPlans(tx, s.pid); err != nil { // an older agent-kanban on a shared board may have written some
			return "", Event{}, err
		}
		e, err := fn(tx)
		e.Who, e.Via = who, via
		return s.pid, e, err
	})
}

// LogBlocked records a refused agent action so humans see it in Activity.
func (s *Store) LogBlocked(who, perm, taskID string) {
	s.write(who, "mcp", func(*sql.Tx) (Event, error) {
		return Event{Action: "was blocked from", Detail: PermNames[perm], TaskID: taskID}, nil
	})
}

var dateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

type domain struct {
	st      Settings
	cols    []Column
	members []Member
	labels  map[string]bool
}

func (s *Store) loadDomain(q querier) (d domain, err error) {
	if d.st, err = getSettings(q, s.pid); err != nil {
		return
	}
	if d.cols, err = getColumns(q, s.pid); err != nil {
		return
	}
	if d.members, err = getMembers(q); err != nil {
		return
	}
	ls, err := getLabels(q, s.pid, nil)
	d.labels = map[string]bool{}
	for _, l := range ls {
		d.labels[l.Name] = true
	}
	return
}

func (d domain) colIDs() []string {
	var ids []string
	for _, c := range d.cols {
		ids = append(ids, c.ID)
	}
	return ids
}

// Validation errors list the valid values so agents can self-correct.
func (d domain) checkCol(id string) error {
	if !slices.Contains(d.colIDs(), id) {
		return fmt.Errorf("unknown column %q; valid: %s", id, strings.Join(d.colIDs(), ", "))
	}
	return nil
}

func (d domain) checkAssignee(name string) error {
	if name == "" {
		return nil
	}
	var names []string
	for _, m := range d.members {
		if m.Name == name {
			return nil
		}
		names = append(names, m.Name)
	}
	return fmt.Errorf("unknown assignee %q; valid: %s", name, strings.Join(names, ", "))
}

func (d domain) isAgent(name string) bool {
	return slices.ContainsFunc(d.members, func(m Member) bool { return m.Name == name && m.Agent })
}

func (d domain) checkLabels(ls []string) error {
	for _, l := range ls {
		if !d.labels[l] {
			return fmt.Errorf("unknown label %q; valid: %s (ask a human to add new labels in Settings)", l, strings.Join(slices.Sorted(maps.Keys(d.labels)), ", "))
		}
	}
	return nil
}

func checkPriority(p string) error {
	if !slices.Contains(Priorities, p) {
		return fmt.Errorf("unknown priority %q; valid: %s", p, strings.Join(Priorities, ", "))
	}
	return nil
}

// checkLink only allows http(s) so a link can never become javascript: in the UI.
func checkLink(link string) error {
	if link == "" {
		return nil
	}
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("link must be an http(s) URL, got %q", link)
	}
	return nil
}

func checkDue(due string) error {
	if due != "" && !dateRe.MatchString(due) {
		return fmt.Errorf("due must be YYYY-MM-DD, got %q", due)
	}
	return nil
}

// newPos returns a sort position in col placed before task `before` (or at the end).
func (s *Store) newPos(q querier, col, before, self string) (float64, error) {
	rows, err := q.Query(`SELECT id,pos FROM tasks WHERE project=? AND col=? AND id<>? ORDER BY pos`, s.pid, col, self)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var ids []string
	var ps []float64
	for rows.Next() {
		var id string
		var p float64
		if err := rows.Scan(&id, &p); err != nil {
			return 0, err
		}
		ids, ps = append(ids, id), append(ps, p)
	}
	if before == "" {
		if len(ps) == 0 {
			return 0, nil
		}
		return ps[len(ps)-1] + 1, nil
	}
	i := slices.Index(ids, before)
	if i < 0 {
		return 0, fmt.Errorf("task %q is not in column %q", before, col)
	}
	prev := ps[i] - 1
	if i > 0 {
		prev = ps[i-1]
	}
	// ponytail: float midpoints; ~50 reorders at one spot before precision runs out — renumber the column if that ever bites
	return (prev + ps[i]) / 2, nil
}

func jsonStr(v any) string { b, _ := json.Marshal(v); return string(b) }

// insertTask adds t, linked to the plan t.PlanID. A plan without an id (an export from before plans had one) goes
// in the task's old columns, for adoptPlans.
func (s *Store) insertTask(tx *sql.Tx, t Task) error {
	if t.PlanID != "" {
		t.Plan, t.PlanStatus, t.PlanPath, t.PlanApproved, t.PlanUpdated = "", "", "", 0, 0
	}
	_, err := tx.Exec(`INSERT INTO tasks(project,id,title,descr,col,priority,assignee,due,labels,checklist,pos,created,updated,link,human,parent,
		plan,plan_status,plan_version,plan_path,plan_approved,plan_updated,story,plan_id,step_of,blocked_by) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, s.pid, t.ID, t.Title, t.Description, t.Column,
		t.Priority, t.Assignee, t.Due, jsonStr(t.Labels), jsonStr(t.Checklist), t.Pos, t.Created, t.Updated, t.Link, t.Human, t.Parent, t.Plan, t.PlanStatus, t.PlanVersion, t.PlanPath, t.PlanApproved, t.PlanUpdated, t.Story, t.PlanID, t.StepOf, jsonStr(cleanIDs(t.BlockedBy)))
	return err
}

// checkParent enforces one level of sub-tasks: parent exists in this project, is top-level, isn't self,
// and self (if it already exists) has no sub-tasks of its own.
func (s *Store) checkParent(q querier, self, parent string) error {
	if parent == "" {
		return nil
	}
	if parent == self {
		return errors.New("a task can't be its own parent")
	}
	p, err := getTask(q, s.pid, parent)
	if err != nil {
		return fmt.Errorf("parent: %w", err)
	}
	if p.Parent != "" {
		return fmt.Errorf("%s is itself a sub-task of %s; sub-tasks are one level deep, so use %s as the parent", p.ID, p.Parent, p.Parent)
	}
	if self != "" {
		var n int
		if err := q.QueryRow(`SELECT count(*) FROM tasks WHERE project=? AND parent=?`, s.pid, self).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("%s has %d sub-task(s), so it can't become a sub-task itself", self, n)
		}
	}
	return nil
}

// lastSeq is the highest number the project has handed out (0: none yet).
func lastSeq(q querier, pid string) (seq int) {
	var raw string
	if q.QueryRow(`SELECT value FROM meta WHERE key=?`, "seq:"+pid).Scan(&raw) == nil {
		json.Unmarshal([]byte(raw), &seq)
	}
	return seq
}

// nextID takes the project's next number (seq:<project>, shared by tasks, stories and plans) and returns it as an id with prefix.
// Writes are serialised (and queued on Postgres), so two writers never get the same number.
func nextID(tx *sql.Tx, pid, prefix string) (string, error) {
	seq := lastSeq(tx, pid) + 1
	return fmt.Sprintf("%s-%d", prefix, seq), putMeta(tx, "seq:"+pid, seq)
}

func (s *Store) CreateTask(who, via string, in TaskInput) (t Task, err error) {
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
		if in.Column == "" {
			in.Column = NewTaskColumn(d.cols, d.st)
		}
		if in.Priority == "" {
			in.Priority = "medium"
		}
		if in.Assignee == "" && via == "ui" {
			in.Assignee = d.st.DefaultAssignee
		}
		if in.Human && d.isAgent(in.Assignee) {
			in.Assignee = "" // human-only tasks never default to an agent
		}
		if in.Labels == nil {
			in.Labels = []string{}
		}
		in.Parent, in.Story = strings.TrimSpace(in.Parent), strings.TrimSpace(in.Story)
		for _, e := range []error{d.checkCol(in.Column), checkPriority(in.Priority), d.checkAssignee(in.Assignee), d.checkLabels(in.Labels), checkDue(in.Due), checkLink(in.Link),
			s.checkParent(tx, "", in.Parent)} {
			if e != nil {
				return Event{}, e
			}
		}
		stepOf := ""
		if in.Parent != "" { // a sub-task is in its parent's story
			p, err := getTask(tx, s.pid, in.Parent)
			if err != nil {
				return Event{}, err
			}
			if in.Story != "" && in.Story != p.Story {
				return Event{}, fmt.Errorf("a sub-task is always in its parent's story; %s is in %s", p.ID, cmp.Or(p.Story, "no story"))
			}
			in.Story = p.Story
			if via != "ui" { // a person's own sub-task is theirs, not a step of the plan
				stepOf = p.PlanID
			}
		} else if err := checkStory(tx, s.pid, in.Story); err != nil {
			return Event{}, err
		}
		links := Task{ID: "the new task", Parent: in.Parent} // how a refusal names it: it has no id yet
		if len(in.BlockedBy) > 0 {
			if err := s.setBlockers(tx, &links, in.BlockedBy, false); err != nil {
				return Event{}, err
			}
		}
		id, err := nextID(tx, s.pid, d.st.Prefix)
		if err != nil {
			return Event{}, err
		}
		pos, err := s.newPos(tx, in.Column, "", "")
		if err != nil {
			return Event{}, err
		}
		checks := []Check{}
		for _, c := range in.Checklist {
			if c = strings.TrimSpace(c); c != "" {
				checks = append(checks, Check{Text: c})
			}
		}
		now := time.Now().UnixMilli()
		t = Task{ID: id, Story: in.Story, Title: in.Title, Description: in.Description, Column: in.Column,
			Priority: in.Priority, Assignee: in.Assignee, Due: in.Due, Link: in.Link, Human: in.Human, Parent: in.Parent, BlockedBy: links.BlockedBy, StepOf: stepOf, Labels: in.Labels, Checklist: checks, Comments: []Comment{},
			Pos: pos, Created: now, Updated: now}
		return Event{Action: "created", TaskID: t.ID, Detail: t.Title}, s.insertTask(tx, t)
	})
	return
}

func (s *Store) UpdateTask(who, via string, p TaskPatch) (t Task, err error) {
	err = s.write(who, via, func(tx *sql.Tx) (Event, error) {
		d, err := s.loadDomain(tx)
		if err != nil {
			return Event{}, err
		}
		if t, err = getTask(tx, s.pid, p.ID); err != nil {
			return Event{}, err
		}
		var changed []string
		if p.Title != nil {
			if strings.TrimSpace(*p.Title) == "" {
				return Event{}, errors.New("title cannot be empty")
			}
			t.Title, changed = *p.Title, append(changed, "title")
		}
		if p.Description != nil {
			t.Description, changed = *p.Description, append(changed, "description")
		}
		if p.Priority != nil {
			if err := checkPriority(*p.Priority); err != nil {
				return Event{}, err
			}
			t.Priority, changed = *p.Priority, append(changed, "priority")
		}
		if p.Claim && p.Assignee != nil && t.Assignee != "" && t.Assignee != *p.Assignee {
			return Event{}, fmt.Errorf("%s is assigned to %s; ask the user before taking it over", t.ID, t.Assignee)
		}
		if p.Assignee != nil {
			if err := d.checkAssignee(*p.Assignee); err != nil {
				return Event{}, err
			}
			t.Assignee, changed = *p.Assignee, append(changed, "assignee")
		}
		if p.Due != nil {
			if err := checkDue(*p.Due); err != nil {
				return Event{}, err
			}
			t.Due, changed = *p.Due, append(changed, "due date")
		}
		if p.Link != nil {
			if err := checkLink(*p.Link); err != nil {
				return Event{}, err
			}
			t.Link, changed = *p.Link, append(changed, "link")
		}
		if p.Human != nil {
			t.Human = *p.Human
			changed = append(changed, map[bool]string{true: "marked human-only", false: "opened to agents"}[t.Human])
			if t.Human && d.isAgent(t.Assignee) && p.Assignee == nil {
				t.Assignee, changed = "", append(changed, "unassigned agent")
			}
		}
		if t.Human && d.isAgent(t.Assignee) {
			return Event{}, fmt.Errorf("%s is human-only; it can't be assigned to agent %q", t.ID, t.Assignee)
		}
		if p.Labels != nil {
			if err := d.checkLabels(*p.Labels); err != nil {
				return Event{}, err
			}
			t.Labels, changed = *p.Labels, append(changed, "labels")
		}
		if p.Checklist != nil {
			t.Checklist, changed = *p.Checklist, append(changed, "checklist")
		}
		if p.EditChecklist != nil {
			if t.Checklist, err = p.EditChecklist(t.Checklist); err != nil {
				return Event{}, err
			}
			changed = append(changed, "checklist")
		}
		story, parent := t.Story, t.Parent
		if p.Parent != nil {
			np := strings.TrimSpace(*p.Parent)
			if err := s.checkParent(tx, t.ID, np); err != nil {
				return Event{}, err
			}
			if np != t.Parent {
				t.Parent = np
				if via == "ui" { // an agent can't free a step of an unapproved plan by moving it
					t.StepOf = ""
				}
				changed = append(changed, map[bool]string{true: "parent → " + np, false: "made top-level"}[np != ""])
				if np != "" {
					pt, err := getTask(tx, s.pid, np)
					if err != nil {
						return Event{}, err
					}
					story = pt.Story // a sub-task is in its parent's story
				}
			}
		}
		if p.BlockedBy != nil || t.Parent != parent {
			old := t.BlockedBy
			ids := old
			if p.BlockedBy != nil {
				ids = *p.BlockedBy
			}
			if err := s.setBlockers(tx, &t, ids, t.Parent != parent); err != nil {
				return Event{}, err
			}
			if slices.Equal(old, t.BlockedBy) {
				if p.BlockedBy != nil { // sent again as it is: fine, as for labels
					changed = append(changed, "blocked by")
				}
			} else {
				changed = append(changed, fmt.Sprintf("blocked by %s → %s", cmp.Or(strings.Join(old, ", "), "nothing"), cmp.Or(strings.Join(t.BlockedBy, ", "), "nothing")))
			}
		}
		if p.Story != nil {
			ns := strings.TrimSpace(*p.Story)
			if t.Parent != "" && ns != story {
				return Event{}, fmt.Errorf("%s is a sub-task: it is always in its parent's story (%s); change the story of %s instead", t.ID, cmp.Or(story, "none"), t.Parent)
			}
			if err := checkStory(tx, s.pid, ns); err != nil {
				return Event{}, err
			}
			story = ns
		}
		if story != t.Story && t.Parent == "" && via != "ui" { // its sub-tasks follow: human-only ones are not an agent's call
			human, err := humanTasks(tx, s.pid, `parent=?`, t.ID)
			if err != nil {
				return Event{}, err
			}
			if len(human) > 0 {
				return Event{}, fmt.Errorf("%s has human-only sub-task(s) %s, which follow its story and agents don't change; ask the user to change the story on the board", t.ID, strings.Join(human, ", "))
			}
		}
		if story != t.Story {
			changed = append(changed, map[bool]string{true: "story → " + story, false: "removed from story " + t.Story}[story != ""])
			t.Story = story
		}
		if len(changed) == 0 {
			return Event{}, errors.New("nothing to update")
		}
		t.Updated = time.Now().UnixMilli()
		_, err = tx.Exec(`UPDATE tasks SET title=?,descr=?,priority=?,assignee=?,due=?,link=?,human=?,labels=?,checklist=?,parent=?,story=?,step_of=?,blocked_by=?,updated=? WHERE project=? AND id=?`,
			t.Title, t.Description, t.Priority, t.Assignee, t.Due, t.Link, t.Human, jsonStr(t.Labels), jsonStr(t.Checklist), t.Parent, t.Story, t.StepOf, jsonStr(cleanIDs(t.BlockedBy)), t.Updated, s.pid, t.ID)
		if err == nil && t.Parent == "" { // sub-tasks follow their parent's story
			_, err = tx.Exec(`UPDATE tasks SET story=? WHERE project=? AND parent=? AND story<>?`, t.Story, s.pid, t.ID, t.Story)
		}
		return Event{Action: "updated", TaskID: t.ID, Detail: strings.Join(changed, ", ")}, err
	})
	return
}

func (s *Store) MoveTask(who, via string, in MoveInput) (t Task, err error) {
	err = s.write(who, via, func(tx *sql.Tx) (Event, error) {
		d, err := s.loadDomain(tx)
		if err != nil {
			return Event{}, err
		}
		if err := d.checkCol(in.Column); err != nil {
			return Event{}, err
		}
		if t, err = getTask(tx, s.pid, in.ID); err != nil {
			return Event{}, err
		}
		from := t.Column
		if t.Pos, err = s.newPos(tx, in.Column, in.Before, t.ID); err != nil {
			return Event{}, err
		}
		t.Column, t.Updated = in.Column, time.Now().UnixMilli()
		if _, err = tx.Exec(`UPDATE tasks SET col=?,pos=?,updated=? WHERE project=? AND id=?`, t.Column, t.Pos, t.Updated, s.pid, t.ID); err != nil {
			return Event{}, err
		}
		if from == in.Column {
			return Event{Action: "reordered", TaskID: t.ID}, nil
		}
		name := in.Column
		for _, c := range d.cols {
			if c.ID == in.Column {
				name = c.Name
			}
		}
		return Event{Action: "moved", TaskID: t.ID, Detail: "→ " + name}, nil
	})
	return
}

// humanTasks lists the project's human-only tasks matching cond: agents may not change them, also not through
// their parent or story.
func humanTasks(q querier, pid, cond string, args ...any) (ids []string, err error) {
	rows, err := q.Query(`SELECT id FROM tasks WHERE project=? AND human<>0 AND (`+cond+`) ORDER BY id`, append([]any{pid}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// deleteTasks deletes the project's tasks matching cond, with their comments and the links to them.
func deleteTasks(tx *sql.Tx, pid, cond string, args ...any) error {
	args = append([]any{pid}, args...)
	if _, err := tx.Exec(`DELETE FROM comments WHERE project=? AND task_id IN (SELECT id FROM tasks WHERE project=? AND (`+cond+`))`, append([]any{pid}, args...)...); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM tasks WHERE project=? AND (`+cond+`)`, args...); err != nil {
		return err
	}
	return dropGoneBlockers(tx, pid)
}

func (s *Store) DeleteTask(who, via, id string) error {
	return s.write(who, via, func(tx *sql.Tx) (Event, error) {
		t, err := getTask(tx, s.pid, id)
		if err != nil {
			return Event{}, err
		}
		if via != "ui" {
			human, err := humanTasks(tx, s.pid, `id=? OR parent=?`, id, id)
			if err != nil {
				return Event{}, err
			}
			if len(human) > 0 {
				return Event{}, fmt.Errorf("deleting %s would delete human-only task(s) %s; ask the user to delete it on the board", id, strings.Join(human, ", "))
			}
		}
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM tasks WHERE project=? AND parent=?`, s.pid, id).Scan(&n); err != nil {
			return Event{}, err
		}
		if err := deleteTasks(tx, s.pid, `id=? OR parent=?`, id, id); err != nil { // its sub-tasks go too
			return Event{}, err
		}
		if err := dropUnusedPlans(tx, s.pid); err != nil {
			return Event{}, err
		}
		detail := t.Title
		if n > 0 {
			detail += fmt.Sprintf(" and %d sub-task(s)", n)
		}
		return Event{Action: "deleted", TaskID: id, Detail: detail}, nil
	})
}

// ---------- board configuration (UI only) ----------

func (s *Store) SaveSettings(who string, st Settings) error {
	return s.write(who, "ui", func(tx *sql.Tx) (Event, error) {
		st.Prefix = strings.ToUpper(regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(st.Prefix, ""))
		if st.Prefix == "" {
			st.Prefix = "KB"
		}
		if st.Perms == nil {
			st.Perms = map[string]bool{}
		}
		if st.Storage != StorageFiles && st.Storage != StorageSupabase {
			st.Storage = ""
		}
		old, err := getSettings(tx, s.pid)
		if err == nil && old.Storage == st.Storage {
			st.legacy = old.legacy // the UI may not send the old keys back
		}
		if st.Storage == StorageSupabase && old.Storage != StorageSupabase {
			if _, err := supabaseConfig(); err != nil { // never switch to a mirror that can't send anything
				return Event{}, fmt.Errorf("the Supabase mirror isn't set up: %w", err)
			}
		}
		if name := strings.TrimSpace(st.Board); name != "" {
			if _, err := tx.Exec(`UPDATE projects SET name=? WHERE id=?`, name, s.pid); err != nil {
				return Event{}, err
			}
		}
		st.Me, st.Board = "", "" // per process / lives in projects
		return Event{Action: "updated settings"}, putMeta(tx, "settings:"+s.pid, st)
	})
}

// NameRe matches ids: columns, members (and MCP agent names), icons.
var NameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// SaveColumns replaces the column list. Removed columns must be empty.
func (s *Store) SaveColumns(who string, cols []Column) error {
	return s.write(who, "ui", func(tx *sql.Tx) (Event, error) {
		if len(cols) == 0 {
			return Event{}, errors.New("a board needs at least one column")
		}
		keep := map[string]bool{}
		for _, c := range cols {
			if !NameRe.MatchString(c.ID) || keep[c.ID] {
				return Event{}, fmt.Errorf("bad or duplicate column id %q", c.ID)
			}
			if strings.TrimSpace(c.Name) == "" {
				return Event{}, errors.New("column name cannot be empty")
			}
			keep[c.ID] = true
		}
		if err := checkRoles(cols); err != nil {
			return Event{}, err
		}
		old, err := getColumns(tx, s.pid)
		if err != nil {
			return Event{}, err
		}
		for _, c := range old {
			var n int
			if err := tx.QueryRow(`SELECT count(*) FROM tasks WHERE project=? AND col=?`, s.pid, c.ID).Scan(&n); err != nil {
				return Event{}, err
			}
			if !keep[c.ID] && n > 0 {
				return Event{}, fmt.Errorf("column %q still has %d tasks", c.Name, n)
			}
		}
		if _, err := tx.Exec(`DELETE FROM columns WHERE project=?`, s.pid); err != nil {
			return Event{}, err
		}
		for i, c := range cols {
			if err := insertColumn(tx, s.pid, c, i); err != nil {
				return Event{}, err
			}
		}
		return Event{Action: "updated columns"}, nil
	})
}

// importIDRe is what an imported task or story id may be: ids become file names in Project files mode.
var importIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// checkImportTasks checks an import file's ids and that every task is in one of its columns (the board shows no other).
func checkImportTasks(b Board) error {
	cols := map[string]bool{}
	for _, c := range b.Columns {
		cols[c.ID] = true
	}
	for _, t := range b.Tasks {
		if !importIDRe.MatchString(t.ID) {
			return fmt.Errorf("task id %q: only letters, digits, - and _ are allowed", t.ID)
		}
		if t.PlanID != "" && !importIDRe.MatchString(t.PlanID) {
			return fmt.Errorf("plan id %q: only letters, digits, - and _ are allowed", t.PlanID)
		}
		if !cols[t.Column] {
			return fmt.Errorf("task %s: column %q is not in the import", t.ID, t.Column)
		}
	}
	for _, st := range b.Stories {
		if !importIDRe.MatchString(st.ID) {
			return fmt.Errorf("story id %q: only letters, digits, - and _ are allowed", st.ID)
		}
	}
	return nil
}

// checkImportParents applies the sub-task rules to an import file: parents exist in it, are top-level and aren't self.
func checkImportParents(ts []Task) error {
	parent := map[string]string{}
	for _, t := range ts {
		parent[t.ID] = t.Parent
	}
	for _, t := range ts {
		if t.Parent == "" {
			continue
		}
		pp, ok := parent[t.Parent]
		switch {
		case t.Parent == t.ID:
			return fmt.Errorf("task %s: a task can't be its own parent", t.ID)
		case !ok:
			return fmt.Errorf("task %s: parent %s is not in the import", t.ID, t.Parent)
		case pp != "":
			return fmt.Errorf("task %s: parent %s is itself a sub-task; sub-tasks are one level deep", t.ID, t.Parent)
		}
	}
	return nil
}

// checkImportStories checks an import file's stories: unique ids (plans' included), every task's story among them,
// and every sub-task in its parent's story.
func checkImportStories(b Board) error {
	ids := map[string]bool{}
	for _, st := range b.Stories {
		if st.ID == "" || ids[st.ID] || strings.TrimSpace(st.Title) == "" {
			return fmt.Errorf("story %q: missing or duplicate id, or no title", st.ID)
		}
		ids[st.ID] = true
	}
	storyOf := map[string]string{}
	for _, t := range b.Tasks {
		storyOf[t.ID] = t.Story
	}
	for _, t := range b.Tasks {
		if ids[t.ID] {
			return fmt.Errorf("%s is both a task and a story", t.ID)
		}
		if _, task := storyOf[t.PlanID]; t.PlanID != "" && (task || ids[t.PlanID]) {
			return fmt.Errorf("%s is both a plan and a task or story", t.PlanID)
		}
		if t.Story != "" && !ids[t.Story] {
			return fmt.Errorf("task %s: story %s is not in the import", t.ID, t.Story)
		}
		if ps, ok := storyOf[t.Parent]; ok && t.Parent != "" && ps != t.Story {
			return fmt.Errorf("sub-task %s: story %q differs from its parent %s's %q; a sub-task is always in its parent's story", t.ID, t.Story, t.Parent, ps)
		}
	}
	return nil
}

// checkRoles allows at most one done and one closed column.
func checkRoles(cols []Column) error {
	seen := map[string]string{}
	for _, c := range cols {
		switch c.Role {
		case "":
			continue
		case RoleDone, RoleClosed:
		default:
			return fmt.Errorf("column %q: unknown role %q; valid: done, closed, or empty", c.Name, c.Role)
		}
		if other, ok := seen[c.Role]; ok {
			return fmt.Errorf("only one %s column allowed (%q and %q)", c.Role, other, c.Name)
		}
		seen[c.Role] = c.Name
	}
	return nil
}

func insertColumn(tx *sql.Tx, pid string, c Column, pos int) error {
	_, err := tx.Exec(`INSERT INTO columns(project,id,name,color,wip,pos,role) VALUES (?,?,?,?,?,?,?)`, pid, c.ID, c.Name, c.Color, max(c.WIP, 0), pos, c.Role)
	return err
}

// SaveMembers replaces the member list (shared by every project); removed members' tasks become unassigned.
func (s *Store) SaveMembers(who string, ms []Member) error {
	unassigned := false
	err := s.write(who, "ui", func(tx *sql.Tx) (Event, error) {
		keep := map[string]bool{}
		for _, m := range ms {
			if !NameRe.MatchString(m.Name) || keep[m.Name] {
				return Event{}, fmt.Errorf("bad or duplicate member name %q (lowercase letters, digits, - _)", m.Name)
			}
			if m.Icon != "" && !NameRe.MatchString(m.Icon) {
				return Event{}, fmt.Errorf("bad icon %q", m.Icon)
			}
			keep[m.Name] = true
		}
		if !keep[s.me] {
			return Event{}, fmt.Errorf("you (%s) can't remove yourself", s.me)
		}
		old, err := getMembers(tx)
		if err != nil {
			return Event{}, err
		}
		for _, m := range old {
			if !keep[m.Name] {
				if _, err := tx.Exec(`UPDATE tasks SET assignee='' WHERE assignee=?`, m.Name); err != nil {
					return Event{}, err
				}
				unassigned = true
			}
		}
		if _, err := tx.Exec(`DELETE FROM members`); err != nil {
			return Event{}, err
		}
		for i, m := range ms {
			if _, err := tx.Exec(`INSERT INTO members(name,color,agent,pos,icon) VALUES (?,?,?,?,?)`, m.Name, m.Color, m.Agent, i, m.Icon); err != nil {
				return Event{}, err
			}
		}
		return Event{Action: "updated members", everywhere: true}, nil
	})
	if err == nil && unassigned { // other projects' tasks changed too: their files, mirror and open boards
		s.reconcileAll()
		s.publish("", Event{T: time.Now().UnixMilli(), Who: who, Via: "sync", Action: "updated members"})
	}
	return err
}

// JoinAgent adds an unknown MCP client as an agent member (no-op if it exists).
func (s *Store) JoinAgent(name string) error {
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM members WHERE name=?`, name).Scan(&n); err != nil || n > 0 {
		return err
	}
	err := s.write(name, "mcp", func(tx *sql.Tx) (Event, error) {
		_, err := tx.Exec(`INSERT INTO members(name,color,agent,pos) VALUES (?,?,1,(SELECT coalesce(max(pos),0)+1 FROM members)) ON CONFLICT(name) DO NOTHING`,
			name, "#56b6c2")
		return Event{Action: "joined as an agent"}, err
	})
	if errors.Is(err, ErrReadOnly) {
		return nil // joins once this server may write (it holds the storage lock)
	}
	return err
}

// rewriteLabels applies fn to every task's and story's label list in this project.
func (s *Store) rewriteLabels(tx *sql.Tx, fn func([]string) []string) error {
	tasks, err := taskLabels(tx, s.pid)
	if err != nil {
		return err
	}
	stories, err := getStories(tx, s.pid, nil)
	if err != nil {
		return err
	}
	set := func(table, id string, old []string) error {
		nl := fn(slices.Clone(old))
		if slices.Equal(nl, old) {
			return nil
		}
		_, err := tx.Exec(`UPDATE `+table+` SET labels=? WHERE project=? AND id=?`, jsonStr(nl), s.pid, id)
		return err
	}
	for _, t := range tasks {
		if err := set("tasks", t.ID, t.Labels); err != nil {
			return err
		}
	}
	for _, st := range stories {
		if err := set("stories", st.ID, st.Labels); err != nil {
			return err
		}
	}
	return nil
}

// SaveLabels replaces the label list (names + colors); removed labels are stripped from tasks and stories.
func (s *Store) SaveLabels(who string, ls []Label) error {
	return s.write(who, "ui", func(tx *sql.Tx) (Event, error) {
		keep := map[string]bool{}
		for _, l := range ls {
			l.Name = strings.TrimSpace(l.Name)
			if l.Name == "" || len(l.Name) > 40 || keep[l.Name] {
				return Event{}, fmt.Errorf("bad or duplicate label %q", l.Name)
			}
			keep[l.Name] = true
		}
		if err := s.rewriteLabels(tx, func(in []string) []string {
			return slices.DeleteFunc(in, func(l string) bool { return !keep[l] })
		}); err != nil {
			return Event{}, err
		}
		if _, err := tx.Exec(`DELETE FROM labels WHERE project=?`, s.pid); err != nil {
			return Event{}, err
		}
		for i, l := range ls {
			if _, err := tx.Exec(`INSERT INTO labels VALUES (?,?,?,?)`, s.pid, strings.TrimSpace(l.Name), l.Color, i); err != nil {
				return Event{}, err
			}
		}
		return Event{Action: "updated labels"}, nil
	})
}

func (s *Store) RenameLabel(who string, in RenameInput) error {
	return s.write(who, "ui", func(tx *sql.Tx) (Event, error) {
		in.To = strings.TrimSpace(in.To)
		if in.To == "" || len(in.To) > 40 {
			return Event{}, errors.New("bad label name")
		}
		var n int
		tx.QueryRow(`SELECT count(*) FROM labels WHERE project=? AND name=?`, s.pid, in.To).Scan(&n)
		if n > 0 {
			return Event{}, fmt.Errorf("label %q already exists", in.To)
		}
		if _, err := tx.Exec(`UPDATE labels SET name=? WHERE project=? AND name=?`, in.To, s.pid, in.From); err != nil {
			return Event{}, err
		}
		err := s.rewriteLabels(tx, func(ls []string) []string {
			for i := range ls {
				if ls[i] == in.From {
					ls[i] = in.To
				}
			}
			return ls
		})
		return Event{Action: "renamed label", Detail: in.From + " → " + in.To}, err
	})
}

func (s *Store) DeleteAllTasks(who string) error {
	return s.write(who, "ui", func(tx *sql.Tx) (Event, error) {
		// task_id also holds story ids, and the stories stay with their comments
		if _, err := tx.Exec(`DELETE FROM comments WHERE project=? AND task_id IN (SELECT id FROM tasks WHERE project=?)`, s.pid, s.pid); err != nil {
			return Event{}, err
		}
		if _, err := tx.Exec(`DELETE FROM tasks WHERE project=?`, s.pid); err != nil {
			return Event{}, err
		}
		return Event{Action: "deleted all tasks"}, dropUnusedPlans(tx, s.pid)
	})
}

// Import replaces this project's board with an export. Members are merged (they are shared).
func (s *Store) Import(who string, b Board) error {
	if len(b.Columns) == 0 {
		return errors.New("import has no columns")
	}
	if err := checkRoles(b.Columns); err != nil {
		return err
	}
	if err := checkImportTasks(b); err != nil {
		return err
	}
	if err := checkImportParents(b.Tasks); err != nil {
		return err
	}
	if err := checkImportBlockers(b.Tasks); err != nil {
		return err
	}
	if err := checkImportStories(b); err != nil {
		return err
	}
	return s.write(who, "ui", func(tx *sql.Tx) (Event, error) {
		for _, t := range []string{"comments", "tasks", "plans", "columns", "labels", "stories"} {
			if _, err := tx.Exec(`DELETE FROM `+t+` WHERE project=?`, s.pid); err != nil {
				return Event{}, err
			}
		}
		for i, c := range b.Columns {
			if err := insertColumn(tx, s.pid, c, i); err != nil {
				return Event{}, err
			}
		}
		for _, m := range b.Members {
			if _, err := tx.Exec(`INSERT INTO members(name,color,agent,pos,icon) VALUES (?,?,?,(SELECT coalesce(max(pos),0)+1 FROM members),?)
				ON CONFLICT(name) DO NOTHING`, m.Name, m.Color, m.Agent, m.Icon); err != nil {
				return Event{}, err
			}
		}
		for i, l := range b.Labels {
			if _, err := tx.Exec(`INSERT INTO labels VALUES (?,?,?,?)`, s.pid, l.Name, l.Color, i); err != nil {
				return Event{}, err
			}
		}
		maxSeq := lastSeq(tx, s.pid) // never back: a number used before the import is not handed out again
		seqOf := func(id string) int {
			var n int
			if i := strings.LastIndex(id, "-"); i >= 0 {
				fmt.Sscan(id[i+1:], &n)
			}
			return n
		}
		for _, st := range b.Stories {
			if st.Labels == nil {
				st.Labels = []string{}
			}
			if checkStoryStatus(st.Status) != nil {
				st.Status = storyOpen
			}
			if err := insertStory(tx, s.pid, st); err != nil {
				return Event{}, fmt.Errorf("story %s: %w", st.ID, err)
			}
			if err := s.importComments(tx, st.ID, st.Comments); err != nil {
				return Event{}, err
			}
			maxSeq = max(maxSeq, seqOf(st.ID))
		}
		plans := map[string]bool{} // already in: the first task on a shared plan brings it
		for _, t := range b.Tasks {
			if t.Plan == "" {
				t.PlanID = ""
			}
			if t.Labels == nil {
				t.Labels = []string{}
			}
			if t.Checklist == nil {
				t.Checklist = []Check{}
			}
			if err := checkLink(t.Link); err != nil { // imports are untrusted files: links must be http(s), like CreateTask
				return Event{}, fmt.Errorf("task %s: %w", t.ID, err)
			}
			if err := s.insertTask(tx, t); err != nil {
				return Event{}, fmt.Errorf("task %s: %w", t.ID, err)
			}
			if plans[t.PlanID] {
				t.Comments = PlainComments(t.Comments) // the plan's came with its first task
			}
			if err := s.importComments(tx, t.ID, t.Comments); err != nil {
				return Event{}, err
			}
			if t.PlanID != "" && !plans[t.PlanID] {
				plans[t.PlanID] = true
				if err := savePlan(tx, s.pid, t); err != nil {
					return Event{}, fmt.Errorf("plan %s: %w", t.PlanID, err)
				}
				if err := movePassages(tx, s.pid, t.ID, t.PlanID); err != nil {
					return Event{}, err
				}
			}
			maxSeq = max(maxSeq, seqOf(t.ID), seqOf(t.PlanID))
		}
		if err := putMeta(tx, "seq:"+s.pid, maxSeq); err != nil {
			return Event{}, err
		}
		b.Settings.Me, b.Settings.Board = "", ""
		if b.Settings.Prefix == "" {
			b.Settings.Prefix = "KB"
		}
		if err := putMeta(tx, "settings:"+s.pid, b.Settings); err != nil {
			return Event{}, err
		}
		if err := adoptPlans(tx, s.pid); err != nil {
			return Event{}, err
		}
		return Event{Action: "imported", Detail: fmt.Sprintf("%d tasks", len(b.Tasks))}, freeSteps(tx, s.pid)
	})
}
