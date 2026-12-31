package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/Rishang/agent-kanban/internal/store"
	"github.com/Rishang/agent-kanban/internal/validators"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ListInput struct {
	Column          string `json:"column,omitempty" jsonschema:"column id or name, e.g. doing or In Progress"`
	Assignee        string `json:"assignee,omitempty" jsonschema:"member name; me = you; none = unassigned"`
	Label           string `json:"label,omitempty" jsonschema:"label name (any case)"`
	Query           string `json:"q,omitempty" jsonschema:"case-insensitive text search in id, title and description"`
	IncludeArchived bool   `json:"include_archived,omitempty" jsonschema:"include auto-archived done and closed tasks"`
}

type IDInput struct {
	ID string `json:"id" jsonschema:"task id, e.g. KB-12 (or just 12)"`
}

type PlanIDInput struct {
	ID string `json:"id" jsonschema:"a task's id, e.g. KB-12, or a plan's, e.g. KBP-7 (or just the number)"`
}

// CommentToolInput is add_comment's input: agents reply to passage comments (on a plan or a story) but don't anchor new ones.
type CommentToolInput struct {
	ID      string `json:"id" jsonschema:"task or story id"`
	Text    string `json:"text" jsonschema:"markdown comment"`
	ReplyTo int64  `json:"reply_to,omitempty" jsonschema:"comment id to answer, e.g. #41 from get_plan's open comments: say what you changed (or why not)"`
}

type StoryIDInput struct {
	ID string `json:"id" jsonschema:"story id, e.g. KBS-9 (or just 9)"`
}

type CheckInput struct {
	ID    string `json:"id" jsonschema:"task id"`
	Item  string `json:"item,omitempty" jsonschema:"checklist item: 0-based index, or (part of) its text"`
	Done  *bool  `json:"done,omitempty" jsonschema:"default true"`
	Index *int   `json:"index,omitempty" jsonschema:"deprecated: use item"` // older skills still send it
}

type StartInput struct {
	ID   string `json:"id" jsonschema:"task id"`
	Note string `json:"note,omitempty" jsonschema:"optional markdown: how you will approach it, or first observations"`
}

type ProgressInput struct {
	ID   string   `json:"id" jsonschema:"task id"`
	Note string   `json:"note,omitempty" jsonschema:"markdown progress note (posted as a comment)"`
	Done []string `json:"done,omitempty" jsonschema:"checklist items now done: indexes or (part of) their text"`
	Add  []string `json:"add,omitempty" jsonschema:"new checklist items to append"`
}

type FinishInput struct {
	ID      string `json:"id" jsonschema:"task id"`
	Summary string `json:"summary" jsonschema:"markdown: what changed and how it was verified"`
	Link    string `json:"link,omitempty" jsonschema:"PR or commit URL (http/https)"`
	Done    bool   `json:"done,omitempty" jsonschema:"move straight to the done column instead of review (needs the finish permission)"`
}

type CloseInput struct {
	ID     string `json:"id" jsonschema:"task id"`
	Reason string `json:"reason" jsonschema:"markdown: why this won't be done (duplicate of KB-3, obsolete, out of scope…)"`
}

var (
	dropRe  = regexp.MustCompile(`(?is)<(script|style|head|nav)\b.*?</(script|style|head|nav)>`)
	tagRe   = regexp.MustCompile(`(?s)<[^>]*>`)
	blankRe = regexp.MustCompile(`\n\s*\n\s*`)
)

// planText is an HTML plan as plain text for agents: no head, styles, scripts or tags.
// ponytail: regex strip, fine for the skill's own templates; use x/net/html if plans get exotic.
func planText(page string) string {
	t := tagRe.ReplaceAllString(dropRe.ReplaceAllString(page, ""), "")
	t = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&quot;", `"`, "&#39;", "'", "&nbsp;", " ", "&amp;", "&").Replace(t)
	return strings.TrimSpace(blankRe.ReplaceAllString(t, "\n"))
}

type CreateMany struct {
	Tasks []store.TaskInput `json:"tasks" jsonschema:"tasks to create, in order"`
}

// agentSchema is the MCP input schema for T as agents see it:
//   - no "due" property: due dates are set by humans in the UI (sending one is rejected by schema validation);
//   - "priority" is an enum of store.Priorities, so clients can check it before calling.
func agentSchema[T any]() *jsonschema.Schema {
	sc, err := jsonschema.For[T](nil)
	if err != nil {
		panic(err)
	}
	var strip func(*jsonschema.Schema)
	strip = func(s *jsonschema.Schema) {
		if s == nil {
			return
		}
		delete(s.Properties, "due")
		if pr := s.Properties["priority"]; pr != nil {
			pr.Enum = []any{""} // "" = the default (medium), as the store treats it
			for _, v := range store.Priorities {
				pr.Enum = append(pr.Enum, v)
			}
			if slices.Contains(pr.Types, "null") { // optional *string in patches
				pr.Enum = append(pr.Enum, nil)
			}
		}
		for _, p := range s.Properties {
			strip(p)
		}
		strip(s.Items)
		for _, d := range s.Defs {
			strip(d)
		}
	}
	strip(sc)
	return sc
}

// Handler serves MCP over streamable HTTP at /mcp?agent=<name>&project=<id>,
// and the same tools over UTCP: a manual at GET /utcp, calls at POST /utcp/{tool} (same query).
// With AGENT_KANBAN_TOKEN set, both need "Authorization: Bearer <token>".
// The agent name attributes every change; unknown agents are added as members.
// project defaults to defProject() (the project the server was started in; "" while it isn't registered).
// baseURL (e.g. http://127.0.0.1:7777) is used to build task links.
func Handler(d *store.DB, defProject func() string, version, baseURL string) http.Handler {
	var mu sync.Mutex
	servers := map[string]*mcp.Server{}
	get := func(r *http.Request) *mcp.Server {
		agent := strings.ToLower(r.URL.Query().Get("agent"))
		if !store.NameRe.MatchString(agent) {
			agent = "agent"
		}
		pid := r.URL.Query().Get("project")
		if pid == "" {
			pid = defProject()
		}
		s, err := d.Project(pid)
		if err != nil {
			return nil // the SDK answers 400; the error is in the server log
		}
		// Any request (initialize, tools/list, a call) counts as connected, so a client shows up as soon as it connects.
		s.Touch(agent)
		if err := s.JoinAgent(agent); err != nil {
			log.Printf("mcp: add agent %s: %v", agent, err)
		}
		mu.Lock()
		defer mu.Unlock()
		key := pid + "|" + agent
		if srv, ok := servers[key]; ok {
			return srv
		}
		srv := newServer(s, agent, version, baseURL)
		servers[key] = srv
		return srv
	}
	mux := http.NewServeMux()
	token := os.Getenv("AGENT_KANBAN_TOKEN") // optional bearer token for /mcp and /utcp; unset = no auth
	mux.Handle("/mcp", noCrossSite(withToken(token, mcp.NewStreamableHTTPHandler(get, &mcp.StreamableHTTPOptions{Stateless: true}))))
	mux.Handle("GET /utcp", noCrossSite(withToken(token, utcpManual(get, version, baseURL, token != ""))))
	mux.Handle("POST /utcp/{tool}", withToken(token, utcpCall(get)))
	return mux
}

// ---------- forgiving input resolution (pure, tested) ----------

// resolveColumn accepts a column id or name in any case ("In Progress", "doing").
func resolveColumn(cols []store.Column, in string) (string, error) {
	in = strings.TrimSpace(in)
	var valid []string
	for _, c := range cols {
		if c.ID == in {
			return c.ID, nil
		}
		valid = append(valid, fmt.Sprintf("%s (%s)", c.ID, c.Name))
	}
	for _, c := range cols {
		if strings.EqualFold(c.ID, in) || strings.EqualFold(c.Name, in) {
			return c.ID, nil
		}
	}
	return "", fmt.Errorf("unknown column %q; valid: %s", in, strings.Join(valid, ", "))
}

// resolveLabels maps labels to their existing spelling (any case); unknown ones pass through for the store to reject.
func resolveLabels(ls []store.Label, in []string) []string {
	out := make([]string, 0, len(in))
	for _, l := range in {
		l = strings.TrimSpace(strings.TrimPrefix(l, "#"))
		for _, have := range ls {
			if strings.EqualFold(have.Name, l) {
				l = have.Name
				break
			}
		}
		out = append(out, l)
	}
	return out
}

// normID turns "12", "kb-12" or " KB-12 " into "KB-12".
func normID(prefix, id string) string {
	id = strings.TrimSpace(id)
	if _, err := strconv.Atoi(id); err == nil {
		return prefix + "-" + id
	}
	return strings.ToUpper(id)
}

// findItem resolves a checklist item by index or unique (case-insensitive) text match.
func findItem(cl []store.Check, item string) (int, error) {
	item = strings.TrimSpace(item)
	if item == "" {
		return 0, errors.New("item is required: a 0-based index or (part of) the item's text")
	}
	if i, err := strconv.Atoi(item); err == nil {
		if i < 0 || i >= len(cl) {
			return 0, fmt.Errorf("item %d out of range; checklist has %d items", i, len(cl))
		}
		return i, nil
	}
	low, match := strings.ToLower(item), -1
	for i, c := range cl {
		t := strings.ToLower(c.Text)
		if t == low {
			return i, nil
		}
		if strings.Contains(t, low) {
			if match >= 0 {
				return 0, fmt.Errorf("item %q matches more than one checklist entry; use its index", item)
			}
			match = i
		}
	}
	if match < 0 {
		texts := make([]string, len(cl))
		for i, c := range cl {
			texts[i] = fmt.Sprintf("%d: %s", i, c.Text)
		}
		return 0, fmt.Errorf("no checklist item matches %q; items: %s", item, strings.Join(texts, "; "))
	}
	return match, nil
}

// pickNext chooses what an agent should work on: its own in-progress task first, else the
// most urgent unassigned (or self-assigned) task in the todo column. Human-only, done and closed work is skipped,
// and so is work that waits for another task or whose plan is not approved.
func pickNext(cols []store.Column, tasks []store.Task, agent string) (best *store.Task, reason string, alts []store.Task) {
	if len(cols) == 0 {
		return nil, "board has no columns", nil
	}
	todo, _ := store.ColByRole(cols, "todo")
	doing, hasDoing := store.ColByRole(cols, "in_progress")
	fin := store.Finished(cols)
	held := heldByPlan(tasks)
	subs := openSubs(cols, tasks) // a parent waits for its sub-tasks; work on those instead
	blockers := store.OpenBlockers(cols, tasks)
	for i := range tasks {
		t := &tasks[i]
		if len(subs[t.ID]) > 0 {
			continue
		}
		if !t.Human && t.Assignee == agent && !fin[t.Column] && t.Column != todo.ID && (!hasDoing || t.Column == doing.ID) {
			if p := held[t.ID]; p != "" {
				return t, "you already have this in progress, but its plan " + p + " is not approved: don't build until a human approves it on the board", nil
			}
			return t, "you already have this in progress; finish it before starting something new", nil
		}
	}
	var cand []store.Task
	var blocked, waiting []string
	for _, t := range tasks {
		if !t.Human && t.Column == todo.ID && (t.Assignee == "" || t.Assignee == agent) && len(subs[t.ID]) == 0 {
			p, bs := held[t.ID], blockers[t.ID]
			if p != "" {
				waiting = append(waiting, t.ID+" ("+p+")")
			}
			if len(bs) > 0 {
				blocked = append(blocked, t.ID+" by "+strings.Join(taskIDs(bs), " and "))
			}
			if p == "" && len(bs) == 0 {
				cand = append(cand, t)
			}
		}
	}
	if len(cand) == 0 && len(blocked)+len(waiting) > 0 {
		var why []string
		if len(blocked) > 0 {
			why = append(why, fmt.Sprintf("%d task(s) are blocked: %s", len(blocked), strings.Join(blocked, ", ")))
		}
		if len(waiting) > 0 {
			why = append(why, fmt.Sprintf("%d task(s) are under a plan that is not approved (a human approves plans on the board): %s", len(waiting), strings.Join(waiting, ", ")))
		}
		return nil, strings.Join(why, "; "), nil
	}
	if len(cand) == 0 {
		return nil, "nothing to pick up: no unassigned, non-human tasks in " + todo.Name, nil
	}
	prio := func(p string) int { // unknown priority (an imported board) ranks last
		if i := slices.Index(store.Priorities, p); i >= 0 {
			return i
		}
		return len(store.Priorities)
	}
	slices.SortStableFunc(cand, func(a, b store.Task) int {
		return cmp.Or(
			cmp.Compare(prio(a.Priority), prio(b.Priority)),
			strings.Compare(cmp.Or(a.Due, "~"), cmp.Or(b.Due, "~")), // no due date sorts last
			cmp.Compare(a.Pos, b.Pos))
	})
	reason = fmt.Sprintf("highest priority (%s) open task in %s", cand[0].Priority, todo.Name)
	if cand[0].Due != "" {
		reason += ", due " + cand[0].Due
	}
	if hasDoing && doing.WIP > 0 {
		n := 0
		for _, t := range tasks {
			if t.Column == doing.ID {
				n++
			}
		}
		if n >= doing.WIP {
			reason += fmt.Sprintf("; note: %s is at its WIP limit (%d/%d), consider finishing something first", doing.Name, n, doing.WIP)
		}
	}
	return &cand[0], reason, cand[1:min(len(cand), 4)]
}

// planOver is the task whose plan t is under: t itself, else its parent or a task on the plan t was added for (an agent
// may have moved t since), whichever plan is not approved, so moving a step never frees it. get finds a task by its id
// or by the id of a plan it is on. The result has no PlanStatus when t is under no plan.
func planOver(t store.Task, get func(id string) (store.Task, bool)) store.Task {
	if t.PlanStatus != "" {
		return t
	}
	over := t
	for _, id := range []string{t.Parent, t.StepOf} {
		if of, ok := get(id); ok && id != "" && of.PlanStatus != "" {
			if store.PlanBlocksBuild(of.PlanStatus) {
				return of
			}
			if over.ID == t.ID {
				over = of
			}
		}
	}
	return over
}

// heldByPlan maps each task that must not be built yet to the id of the plan it is under.
func heldByPlan(tasks []store.Task) map[string]string {
	byID := map[string]store.Task{}
	for _, t := range tasks {
		byID[t.ID] = t
		if t.PlanID != "" {
			byID[t.PlanID] = t
		}
	}
	out := map[string]string{}
	for _, t := range tasks {
		of := planOver(t, func(id string) (store.Task, bool) { o, ok := byID[id]; return o, ok })
		if store.PlanBlocksBuild(of.PlanStatus) {
			out[t.ID] = of.PlanID
		}
	}
	return out
}

func checkDone(cl []store.Check) string {
	if len(cl) == 0 {
		return ""
	}
	n := 0
	for _, c := range cl {
		if c.Done {
			n++
		}
	}
	return fmt.Sprintf("%d/%d", n, len(cl))
}

// openSubs maps each parent id to its sub-tasks that are not done or closed.
func openSubs(cols []store.Column, tasks []store.Task) map[string][]store.Task {
	fin := store.Finished(cols)
	out := map[string][]store.Task{}
	for _, t := range tasks {
		if t.Parent != "" && !fin[t.Column] {
			out[t.Parent] = append(out[t.Parent], t)
		}
	}
	return out
}

func taskIDs(tasks []store.Task) []string {
	ids := make([]string, len(tasks))
	for i, t := range tasks {
		ids[i] = t.ID
	}
	return ids
}

// withColumns lists tasks as "KB-12 [review], KB-3 [todo]". No titles: some may be human-only.
func withColumns(tasks []store.Task) string {
	ids := make([]string, len(tasks))
	for i, t := range tasks {
		ids[i] = fmt.Sprintf("%s [%s]", t.ID, t.Column)
	}
	return strings.Join(ids, ", ")
}

// inProgress reports whether tasks in column id are being worked on: it is where start_task moves them, or has the
// same role.
func inProgress(cols []store.Column, id string) bool {
	doing, ok := store.ColByRole(cols, "in_progress")
	i := slices.IndexFunc(cols, func(c store.Column) bool { return c.ID == id })
	return ok && doing.ID == id || i >= 0 && store.ColRole(cols, i) == "in_progress"
}

// started reports whether a task in column id has been started: it is in progress, done, or in review or an open
// column after it. A column between in progress and review doesn't count: it may be one for blocked tasks.
func started(cols []store.Column, id string) bool {
	at := func(id string) int { return slices.IndexFunc(cols, func(c store.Column) bool { return c.ID == id }) }
	doing, ok := store.ColByRole(cols, "in_progress")
	done, _ := store.DoneColumn(cols)
	if inProgress(cols, id) || id == done.ID {
		return true
	}
	if !ok || store.Finished(cols)[id] {
		return false
	}
	for i := at(doing.ID) + 1; i <= at(id); i++ {
		if store.ColRole(cols, i) == "review" {
			return true
		}
	}
	return false
}

// blockedNote tells an agent that goes on with a task which of its blockers are open (again); "" for none.
func blockedNote(open []store.Task) string {
	switch len(open) {
	case 0:
		return ""
	case 1:
		return "\nnote: " + withColumns(open) + ", which this waits for, is not finished"
	}
	return "\nnote: " + withColumns(open) + ", which this waits for, are not finished"
}

// blockedMarks maps each unfinished task to the " ⛔KB-12,KB-3" its line gets for the open tasks it waits for.
func blockedMarks(cols []store.Column, tasks []store.Task) map[string]string {
	fin, open, out := store.Finished(cols), store.OpenBlockers(cols, tasks), map[string]string{}
	for _, t := range tasks {
		if bs := open[t.ID]; len(bs) > 0 && !fin[t.Column] {
			out[t.ID] = " ⛔" + strings.Join(taskIDs(bs), ",")
		}
	}
	return out
}

// linkLines shows what t waits for, what its parent waits for, and the tasks t holds up; all is the board's tasks.
func linkLines(cols []store.Column, all []store.Task, t store.Task) string {
	var out strings.Builder
	add := func(label string, on func(store.Task) bool) {
		if ts := slices.DeleteFunc(slices.Clone(all), func(o store.Task) bool { return !on(o) }); len(ts) > 0 {
			out.WriteString("\n" + label + ": " + withColumns(ts))
		}
	}
	// Its own list in full, finished ones too: update_task replaces the whole list.
	add("waits for", func(o store.Task) bool { return slices.Contains(t.BlockedBy, o.ID) })
	if i := slices.IndexFunc(all, func(o store.Task) bool { return o.ID == t.Parent }); i >= 0 {
		add("its parent waits for", func(o store.Task) bool { return slices.Contains(all[i].BlockedBy, o.ID) })
	}
	fin, open := store.Finished(cols), store.OpenBlockers(cols, all)
	add("holds up", func(o store.Task) bool {
		return !fin[o.Column] && slices.ContainsFunc(open[o.ID], func(b store.Task) bool { return b.ID == t.ID })
	})
	return out.String()
}

// titledBlockers replaces the titles in a blocked_by list, in any case, with the ids of the earlier items of the same
// create_tasks call. made maps their titles to ids, "" when several have the same one; isTask tells an id from a title.
func titledBlockers(refs []string, made map[string]string, isTask func(string) bool) ([]string, error) {
	var out []string
	for _, ref := range refs {
		if ref = strings.TrimSpace(ref); ref != "" && !isTask(ref) {
			id, ok := made[strings.ToLower(ref)]
			if !ok {
				return nil, fmt.Errorf("blocked_by: %q is neither a task's id nor the title of an earlier item that was created", ref)
			}
			if id == "" {
				return nil, fmt.Errorf("blocked_by: more than one earlier item is titled %q; create this one afterwards, with the id", ref)
			}
			ref = id
		}
		out = append(out, ref)
	}
	return out, nil
}

// subProgress maps each parent id to "done/total" over its sub-tasks.
func subProgress(cols []store.Column, tasks []store.Task) map[string]string {
	fin := store.Finished(cols)
	done, total := map[string]int{}, map[string]int{}
	for _, t := range tasks {
		if t.Parent != "" {
			total[t.Parent]++
			if fin[t.Column] {
				done[t.Parent]++
			}
		}
	}
	out := map[string]string{}
	for p, n := range total {
		out[p] = fmt.Sprintf("%d/%d", done[p], n)
	}
	return out
}

// ---------- server ----------

func newServer(s *store.Store, agent, version, baseURL string) *mcp.Server {
	link := baseURL + "/#" + s.ProjectID() + "/"
	srv := mcp.NewServer(&mcp.Implementation{Name: "agent-kanban", Version: version}, &mcp.ServerOptions{
		Instructions: "Kanban board for project " + s.ProjectID() + ", shared live with the humans on this project. " +
			"Use it proactively for any non-trivial coding work:\n" +
			"1. next_task (or my_tasks) to see what to work on; create_task / create_tasks when the user asks for work that has no task yet.\n" +
			"2. start_task when you begin: it assigns you, moves the task to in progress and posts your note on how you will approach it.\n" +
			"3. update_progress as you go: tick checklist items, post short notes about decisions and blockers.\n" +
			"4. finish_task when done: summary of what changed and how it was verified, plus the PR link; it goes to review.\n" +
			"A task that should not be done at all (duplicate, obsolete, won't fix) is closed with close_task and a reason, not finished.\n" +
			"Tasks can have sub-tasks one level deep (parent on create_task/update_task). Work on the sub-tasks; a parent can't be finished while any is open.\n" +
			"A task can wait for others (blocked_by on create_task/create_tasks/update_task): link B to A only if B can't be built or checked without A's finished result. next_task skips a blocked task (⛔KB-12) and start_task refuses it until its blockers are done or closed.\n" +
			"For non-trivial work, attach an implementation plan with set_plan before coding; add its steps as sub-tasks or checklist items at once, so the human sees them before approving it on the board, and build only once get_plan says approved. " +
			"One plan can cover several tasks (set_plan tasks=); a sub-task without its own plan is under its parent's.\n" +
			"Stories (optional) group tasks: create_task/update_task story=, list_stories, create_story.\n" +
			"Every result includes the task url; share it with the user. Columns and labels accept names in any case; ids accept 12 or KB-12 (stories are KBS-9, plans KBP-7). " +
			"Tasks marked human-only are not yours: they are hidden from list_tasks and read-only. If a call returns permission denied, don't retry; tell the user.",
	})

	// Replies are one compact text block: no structured output, no output schema, and mutating
	// tools return a one-line status only (the agent just sent the data, it does not need it echoed).
	text := func(st string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: st}}}
	}
	line := func(t store.Task, comments int) string {
		st := fmt.Sprintf("%s [%s] %s %q", t.ID, t.Column, t.Priority, t.Title)
		if t.Parent != "" {
			st += " ↳" + t.Parent
		}
		if t.Story != "" {
			st += " ⊂" + t.Story
		}
		if t.Assignee != "" {
			st += " @" + t.Assignee
		}
		if t.Due != "" {
			st += " due " + t.Due
		}
		if len(t.Labels) > 0 {
			st += " #" + strings.Join(t.Labels, " #")
		}
		if c := checkDone(t.Checklist); c != "" {
			st += " [" + c + "]"
		}
		if comments > 0 {
			st += fmt.Sprintf(" (%d comments)", comments)
		}
		if t.PlanStatus != "" {
			st += fmt.Sprintf(" {plan %s v%d %s}", t.PlanID, t.PlanVersion, t.PlanStatus)
		}
		return st
	}
	urlNote := "task url = " + link + "<id>"
	taskStatus := func(verb string, t store.Task, b store.Board) string {
		col := t.Column
		for _, c := range b.Columns {
			if c.ID == t.Column {
				col = c.Name
			}
		}
		st := fmt.Sprintf("%s %s %q → %s", verb, t.ID, t.Title, col)
		if t.Assignee != "" {
			st += " · assigned " + t.Assignee
		}
		if c := checkDone(t.Checklist); c != "" {
			st += " · checklist " + c
		}
		return st + " · " + link + t.ID
	}

	meta := func() (store.Board, error) { return s.Meta() }
	// id reads an id as given: 12 is story KBS-12 or plan KBP-12 if there is one, else KB-12 (they share the numbers).
	id := func(b store.Board, raw string) string {
		if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil {
			if st, err := s.Story(fmt.Sprintf("%s-%d", store.StoryPrefix(b.Settings.Prefix), n)); err == nil {
				return st.ID
			}
			if p := fmt.Sprintf("%s-%d", store.PlanPrefix(b.Settings.Prefix), n); s.PlanTask(p) != p {
				return p
			}
		}
		return normID(b.Settings.Prefix, raw)
	}

	// blockerIDs reads a blocked_by list as given.
	blockerIDs := func(b store.Board, raw []string) []string {
		out := make([]string, len(raw))
		for i, r := range raw {
			out[i] = id(b, r)
		}
		return out
	}

	// planOf is planOver on the board as it is now.
	planOf := func(t store.Task) store.Task {
		return planOver(t, func(id string) (store.Task, bool) {
			o, err := s.Task(s.PlanTask(id))
			return o, err == nil
		})
	}
	// covers lists the other tasks on t's plan.
	covers := func(t store.Task) string {
		tasks, err := s.Tasks()
		if err != nil {
			return ""
		}
		var ids []string
		for _, ts := range store.PlanTasks(tasks) {
			for _, o := range ts {
				if o.PlanID != t.PlanID || o.ID == t.ID {
					continue
				}
				if o.Human {
					o.ID += " (human-only)"
				}
				ids = append(ids, o.ID)
			}
		}
		if len(ids) == 0 {
			return ""
		}
		return ", also covers " + strings.Join(ids, ", ")
	}

	// planWork reminds the agent to list the work of a plan sent for review, so the human approves it knowing the tasks.
	planWork := func(t store.Task) string {
		tasks, err := s.Tasks()
		if err != nil || t.PlanStatus != "awaiting" {
			return ""
		}
		work := len(t.Checklist) > 0 || covers(t) != "" // the tasks of a shared plan are its list
		for _, k := range tasks {
			work = work || k.Parent == t.ID
		}
		switch {
		case !work:
			how := "update_progress add="
			if t.Parent == "" { // sub-tasks are one level deep
				how = "create_tasks with parent=" + t.ID + " for steps that ship on their own, " + how + " for the rest"
			}
			return "\nNo tasks yet: add the plan's steps to " + t.ID + " now, before asking for review, so the human sees what they approve: " + how
		case t.PlanVersion > 1:
			return "\nKeep its sub-tasks and checklist in step with this version"
		}
		return ""
	}

	// guard checks every perm, rejects human-only tasks and makes sure the agent is a member.
	guard := func(b store.Board, taskID string, perms ...string) error {
		if !slices.ContainsFunc(b.Members, func(m store.Member) bool { return m.Name == agent }) {
			if err := s.JoinAgent(agent); err != nil {
				return err
			}
		}
		if taskID != "" {
			if t, err := s.Task(taskID); err == nil && t.Human {
				return fmt.Errorf("%s is a human-only task; agents skip it. Pick another task (next_task) or ask the user", taskID)
			}
		}
		for _, perm := range perms {
			if !b.Settings.Perms[perm] {
				s.LogBlocked(agent, perm, taskID)
				return fmt.Errorf("permission denied: agents may not %s on this board (a human can change this in Settings → MCP & skill)", store.PermNames[perm])
			}
		}
		return nil
	}
	// noOpenSubs refuses to finish a parent while any of its sub-tasks is still open, listing them.
	noOpenSubs := func(taskID string) error {
		b, err := meta()
		if err != nil {
			return err
		}
		tasks, err := s.Tasks()
		if err != nil {
			return err
		}
		open := openSubs(b.Columns, tasks)[taskID]
		if len(open) == 0 {
			return nil
		}
		return fmt.Errorf("%s has %d open sub-task(s): %s. Finish or close them first", taskID, len(open), withColumns(open))
	}
	// canStart refuses to start a task that waits for an unfinished one, or to finish it without a start. If it was
	// started already, for example because its blocker was reopened, work goes on and note says so. t can be a task to be created.
	canStart := func(b store.Board, t store.Task) (note string, err error) {
		tasks, err := s.Tasks()
		if err != nil {
			return "", err
		}
		tasks = append(slices.DeleteFunc(tasks, func(o store.Task) bool { return o.ID == t.ID }), t)
		open := store.OpenBlockers(b.Columns, tasks)[t.ID]
		if len(open) > 0 && !started(b.Columns, t.Column) {
			return "", fmt.Errorf("%s is blocked by %s. Pick another task (next_task), or ask the user", t.ID, withColumns(open))
		}
		return blockedNote(open), nil
	}
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}

	// ---- read

	mcp.AddTool(srv, &mcp.Tool{Name: "get_board", Annotations: ro,
		Description: "Board metadata: columns in order (task counts, WIP limits, workflow role), labels, members, priorities and your permissions. " +
			"Call this once at the start of a session."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			if err := guard(b, ""); err != nil {
				return nil, nil, err
			}
			tasks, err := s.Tasks()
			if err != nil {
				return nil, nil, err
			}
			fin := store.Finished(b.Columns)
			open := 0
			count := map[string]int{}
			for _, t := range tasks {
				count[t.Column]++
				if t.Assignee == agent && !fin[t.Column] {
					open++
				}
			}
			var o strings.Builder
			fmt.Fprintf(&o, "project %s (%s); you are %s, %d open task(s) assigned to you; %s\ncolumns:", s.ProjectID(), b.Settings.Board, agent, open, urlNote)
			for i, c := range b.Columns {
				fmt.Fprintf(&o, "\n- %s %q role=%s tasks=%d", c.ID, c.Name, store.ColRole(b.Columns, i), count[c.ID])
				if c.WIP > 0 {
					fmt.Fprintf(&o, " wip=%d", c.WIP)
				}
			}
			o.WriteString("\nlabels:")
			for _, l := range b.Labels {
				fmt.Fprintf(&o, " %s(%d)", l.Name, l.Tasks)
			}
			o.WriteString("\nmembers:")
			for _, m := range b.Members {
				o.WriteString(" " + m.Name)
				if m.Agent {
					o.WriteString("(agent)")
				}
			}
			switch b.Settings.Storage {
			case store.StorageFiles:
				o.WriteString("\nplans: repo files in " + store.PlanDir + "/ (edit the .mdx with your own tools; set_plan path= once to link a new one; status only via set_plan)")
				o.WriteString("\ntickets: also exported to " + store.TicketDir + "/<id>.yml for open tickets (read them for context; read-only: change tickets through these tools, file edits are overwritten)")
			case store.StorageSupabase:
				o.WriteString("\nplans and tickets: on the board, mirrored to Supabase (set_plan path= or body=)")
			default:
				o.WriteString("\nplans: on the board (set_plan path= or body=)")
			}
			o.WriteString("\npriorities: " + strings.Join(b.Priorities, ">") + "\npermissions:")
			for _, k := range slices.Sorted(maps.Keys(store.PermNames)) {
				mark := "+"
				if !b.Settings.Perms[k] {
					mark = "-"
				}
				o.WriteString(" " + mark + k)
			}
			return text(o.String()), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "list_labels", Annotations: ro, Description: "All labels with task counts."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			names := make([]string, len(b.Labels))
			for i, l := range b.Labels {
				names[i] = fmt.Sprintf("%s(%d)", l.Name, l.Tasks)
			}
			return text(strings.Join(names, " ")), nil, nil
		})

	// listTasks renders matching tasks as one line each, in board order.
	listTasks := func(in ListInput, mine bool) (string, error) {
		b, err := meta()
		if err != nil {
			return "", err
		}
		if in.Column != "" {
			if in.Column, err = resolveColumn(b.Columns, in.Column); err != nil {
				return "", err
			}
		}
		if mine {
			in.Assignee = agent
		}
		if strings.EqualFold(in.Assignee, "me") {
			in.Assignee = agent
		}
		if in.Label != "" {
			in.Label = resolveLabels(b.Labels, []string{in.Label})[0]
		}
		tasks, err := s.Tasks()
		if err != nil {
			return "", err
		}
		ncomments, err := s.CommentCounts()
		if err != nil {
			return "", err
		}
		fin := store.Finished(b.Columns)
		subs, marks := subProgress(b.Columns, tasks), blockedMarks(b.Columns, tasks)
		q := strings.ToLower(in.Query)
		var lines []string
		hidden := 0
		for _, c := range b.Columns { // column order, then position
			for _, t := range tasks {
				if t.Column != c.ID || (in.Column != "" && t.Column != in.Column) ||
					(mine && fin[t.Column]) ||
					(in.Assignee != "" && !(t.Assignee == in.Assignee || strings.EqualFold(in.Assignee, "none") && t.Assignee == "")) ||
					(in.Label != "" && !slices.Contains(t.Labels, in.Label)) ||
					(q != "" && !strings.Contains(strings.ToLower(t.ID+" "+t.Title+" "+t.Description), q)) ||
					(!in.IncludeArchived && store.Archived(t, b.Settings, fin)) {
					continue
				}
				if t.Human {
					hidden++
					continue
				}
				l := line(t, ncomments[t.ID]) + marks[t.ID]
				if p := subs[t.ID]; p != "" {
					l += " {sub-tasks " + p + "}"
				}
				lines = append(lines, l)
			}
		}
		out := fmt.Sprintf("%d task(s); %s\n%s", len(lines), urlNote, strings.Join(lines, "\n"))
		if hidden > 0 {
			out += fmt.Sprintf("\n(%d human-only task(s) hidden)", hidden)
		}
		return out, nil
	}

	mcp.AddTool(srv, &mcp.Tool{Name: "list_tasks", Annotations: ro,
		Description: "List tasks, one line each, in board order. Filters: column (id or name), assignee (me / none / name), label, q (text). Human-only tasks are left out (the count is reported). ⛔KB-12 marks a task that waits for KB-12. Use get_task for the description and comments."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in ListInput) (*mcp.CallToolResult, any, error) {
			out, err := listTasks(in, false)
			if err != nil {
				return nil, nil, err
			}
			return text(out), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "my_tasks", Annotations: ro,
		Description: "Your open tasks (assigned to you, not done or closed). Check this when resuming work."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			out, err := listTasks(ListInput{}, true)
			if err != nil {
				return nil, nil, err
			}
			return text(out), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "next_task", Annotations: ro,
		Description: "Suggest what to work on next: your own in-progress task if you have one, otherwise the most urgent unassigned task in the todo column " +
			"(priority, then due date, then board order), skipping human-only tasks, blocked tasks, parents with open sub-tasks and tasks whose plan is not approved yet. Returns the reason and a few alternatives. Follow with start_task."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			tasks, err := s.Tasks()
			if err != nil {
				return nil, nil, err
			}
			best, reason, alts := pickNext(b.Columns, tasks, agent)
			if best == nil {
				return text("Nothing to pick up: " + reason), nil, nil
			}
			out := fmt.Sprintf("Next: %s (%s)\n%s", line(*best, 0), reason, link+best.ID)
			out += blockedNote(store.OpenBlockers(b.Columns, tasks)[best.ID])
			for _, a := range alts {
				out += "\nalt: " + line(a, 0)
			}
			return text(out), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "get_task", Annotations: ro, Description: "Full task: description (markdown), checklist, sub-tasks, the tasks it waits for and holds up, and comments (with ids for reply_to). id accepts 12 or KB-12."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in IDInput) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			t, err := s.Task(id(b, in.ID))
			if err != nil {
				return nil, nil, err
			}
			var o strings.Builder
			o.WriteString(line(t, 0) + "\n" + link + t.ID)
			if t.Link != "" {
				o.WriteString("\nlink: " + t.Link)
			}
			if of := planOf(t); of.Plan != "" {
				fmt.Fprintf(&o, "\nplan: %s v%d %s%s (get_plan to read it)", of.PlanID, of.PlanVersion, of.PlanStatus, covers(of))
				if of.ID == t.Parent {
					o.WriteString("; it is the parent's: this sub-task has none of its own")
				} else if of.ID != t.ID {
					o.WriteString("; this task was added as a step of it")
				}
			}
			all, err := s.Tasks()
			if err != nil {
				return nil, nil, err
			}
			for _, p := range all {
				if p.ID == t.Parent {
					fmt.Fprintf(&o, "\nparent: %s %q", p.ID, p.Title)
				}
			}
			o.WriteString(linkLines(b.Columns, all, t))
			marks := blockedMarks(b.Columns, all)
			var kids []string
			for _, k := range all {
				if k.Parent == t.ID {
					kids = append(kids, "\n- "+line(k, 0)+marks[k.ID])
				}
			}
			if len(kids) > 0 {
				fmt.Fprintf(&o, "\nsub-tasks (%s):%s", subProgress(b.Columns, all)[t.ID], strings.Join(kids, ""))
			}
			for i, c := range t.Checklist {
				mark := " "
				if c.Done {
					mark = "x"
				}
				fmt.Fprintf(&o, "\n%d. [%s] %s", i, mark, c.Text)
			}
			if t.Description != "" {
				o.WriteString("\n\n" + t.Description)
			}
			writeComments(&o, t.Comments)
			return text(o.String()), nil, nil
		})

	// ---- write

	createOne := func(b store.Board, in store.TaskInput) (store.Task, error) {
		var err error
		if in.Column != "" {
			if in.Column, err = resolveColumn(b.Columns, in.Column); err != nil {
				return store.Task{}, err
			}
		}
		in.Labels = resolveLabels(b.Labels, in.Labels)
		in.Priority = strings.ToLower(strings.TrimSpace(in.Priority))
		if strings.TrimSpace(in.Parent) != "" {
			in.Parent = id(b, in.Parent)
		}
		if strings.TrimSpace(in.Story) != "" {
			in.Story = id(b, in.Story)
		}
		if strings.EqualFold(in.Assignee, "me") {
			in.Assignee = agent
		}
		in.BlockedBy = blockerIDs(b, in.BlockedBy)
		if col := cmp.Or(in.Column, store.NewTaskColumn(b.Columns, b.Settings)); started(b.Columns, col) {
			if _, err := canStart(b, store.Task{ID: "the new task", Parent: in.Parent, BlockedBy: in.BlockedBy}); err != nil {
				return store.Task{}, fmt.Errorf("%w; to only create it, pass a column other than %s", err, col)
			}
		}
		return s.CreateTask(agent, "mcp", in)
	}

	mcp.AddTool(srv, &mcp.Tool{Name: "create_task", InputSchema: agentSchema[store.TaskInput](),
		Description: "Create a task. Search first (list_tasks q=…) to avoid duplicates. Column and labels accept names in any case; assignee accepts me. " +
			"Write the description in markdown: goal, approach, acceptance criteria; add a checklist for multi-step work. " +
			"Pass parent to make it a sub-task of a top-level task (one level deep), and blocked_by=[\"12\"] when it can only start once KB-12 is finished (then it can't be created in progress before that)."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in store.TaskInput) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			if err := guard(b, "", "create"); err != nil {
				return nil, nil, err
			}
			t, err := createOne(b, in)
			if err != nil {
				return nil, nil, err
			}
			return text(taskStatus("Created", t, b)), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "create_tasks", InputSchema: agentSchema[CreateMany](),
		Description: "Create several tasks at once, e.g. when breaking a feature into steps. Each item takes the same fields as create_task; " +
			"its blocked_by also takes the title of an earlier item in the same call. " +
			"Valid items are created even if others fail; errors are reported per item."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in CreateMany) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			if err := guard(b, "", "create"); err != nil {
				return nil, nil, err
			}
			if len(in.Tasks) == 0 || len(in.Tasks) > 50 {
				return nil, nil, errors.New("pass between 1 and 50 tasks")
			}
			var made, errs []string
			ids := map[string]string{} // by title, for titledBlockers
			isTask := func(raw string) bool { _, err := s.Task(id(b, raw)); return err == nil }
			for i, ti := range in.Tasks {
				var t store.Task
				if ti.BlockedBy, err = titledBlockers(ti.BlockedBy, ids, isTask); err == nil {
					t, err = createOne(b, ti)
				}
				if err != nil {
					errs = append(errs, fmt.Sprintf("task %d (%q): %v", i, ti.Title, err))
					continue
				}
				made = append(made, fmt.Sprintf("%s %q", t.ID, t.Title))
				title := strings.ToLower(t.Title)
				if _, twin := ids[title]; twin {
					t.ID = ""
				}
				ids[title] = t.ID
			}
			st := fmt.Sprintf("Created %d task(s): %s · %s", len(made), strings.Join(made, ", "), urlNote)
			if len(errs) > 0 {
				st += fmt.Sprintf("\n%d failed:\n%s", len(errs), strings.Join(errs, "\n"))
			}
			return text(st), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "update_task", InputSchema: agentSchema[store.TaskPatch](),
		Description: "Change task fields. Only the fields you pass change; labels, checklist (use update_progress to tick or add items) and blocked_by replace the whole list. " +
			"Use start_task / finish_task / move_task to change column."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in store.TaskPatch) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			in.ID = id(b, in.ID)
			if err := guard(b, in.ID, "edit"); err != nil {
				return nil, nil, err
			}
			if in.Labels != nil {
				l := resolveLabels(b.Labels, *in.Labels)
				in.Labels = &l
			}
			if in.Priority != nil {
				p := strings.ToLower(strings.TrimSpace(*in.Priority))
				in.Priority = &p
			}
			if in.Assignee != nil && strings.EqualFold(*in.Assignee, "me") {
				in.Assignee = &agent
			}
			if in.Parent != nil && strings.TrimSpace(*in.Parent) != "" {
				p := id(b, *in.Parent)
				in.Parent = &p
			}
			if in.Story != nil && strings.TrimSpace(*in.Story) != "" {
				p := id(b, *in.Story)
				in.Story = &p
			}
			if in.BlockedBy != nil {
				l := blockerIDs(b, *in.BlockedBy)
				in.BlockedBy = &l
			}
			t, err := s.UpdateTask(agent, "mcp", in)
			if err != nil {
				return nil, nil, err
			}
			return text(taskStatus("Updated", t, b)), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "check_item", Description: "Mark one checklist item done (default) or not done. item is its index or (part of) its text."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in CheckInput) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			in.ID = id(b, in.ID)
			if err := guard(b, in.ID, "edit"); err != nil {
				return nil, nil, err
			}
			if in.Item == "" && in.Index != nil {
				in.Item = strconv.Itoa(*in.Index)
			}
			t, err := s.UpdateTask(agent, "mcp", store.TaskPatch{ID: in.ID, EditChecklist: func(cl []store.Check) ([]store.Check, error) {
				i, err := findItem(cl, in.Item)
				if err != nil {
					return nil, err
				}
				cl[i].Done = in.Done == nil || *in.Done
				return cl, nil
			}})
			if err != nil {
				return nil, nil, err
			}
			return text(taskStatus("Checked", t, b)), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "move_task", Description: "Move a task to another column (id or name) or reorder it within one (before = task id). A blocked task that isn't started can't go to in progress, review or done."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in store.MoveInput) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			in.ID = id(b, in.ID)
			if in.Before != "" {
				in.Before = id(b, in.Before)
			}
			if in.Column, err = resolveColumn(b.Columns, in.Column); err != nil {
				return nil, nil, err
			}
			perm := "move"
			switch store.ColRole(b.Columns, slices.IndexFunc(b.Columns, func(c store.Column) bool { return c.ID == in.Column })) {
			case store.RoleDone:
				perm = "finish"
			case store.RoleClosed:
				perm = "close"
			}
			if err := guard(b, in.ID, perm); err != nil {
				return nil, nil, err
			}
			if perm == "finish" {
				if err := noOpenSubs(in.ID); err != nil {
					return nil, nil, err
				}
			}
			if started(b.Columns, in.Column) {
				t, err := s.Task(in.ID)
				if err != nil {
					return nil, nil, err
				}
				if _, err := canStart(b, t); err != nil {
					return nil, nil, err
				}
			}
			t, err := s.MoveTask(agent, "mcp", in)
			if err != nil {
				return nil, nil, err
			}
			return text(taskStatus("Moved", t, b)), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "start_task",
		Description: "Start working on a task: assigns it to you, moves it to the in-progress column and posts your note (how you will approach it) as a comment. " +
			"Refuses tasks assigned to someone else and tasks blocked by an unfinished one. Call this before you begin coding."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in StartInput) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			in.ID = id(b, in.ID)
			if err := guard(b, in.ID, "edit", "move"); err != nil {
				return nil, nil, err
			}
			t, err := s.Task(in.ID)
			if err != nil {
				return nil, nil, err
			}
			if t.Assignee != "" && t.Assignee != agent {
				return nil, nil, fmt.Errorf("%s is assigned to %s; ask the user before taking it over", t.ID, t.Assignee)
			}
			doing, ok := store.ColByRole(b.Columns, "in_progress")
			if !ok {
				return nil, nil, errors.New("this board has no in-progress column; use move_task")
			}
			note, err := canStart(b, t) // before anything changes
			if err != nil {
				return nil, nil, err
			}
			if t.Assignee != agent {
				if t, err = s.UpdateTask(agent, "mcp", store.TaskPatch{ID: t.ID, Assignee: &agent, Claim: true}); err != nil {
					return nil, nil, err
				}
			}
			if t.Column != doing.ID {
				if t, err = s.MoveTask(agent, "mcp", store.MoveInput{ID: t.ID, Column: doing.ID}); err != nil {
					return nil, nil, err
				}
			}
			if strings.TrimSpace(in.Note) != "" && b.Settings.Perms["comment"] {
				if _, err := s.AddComment(agent, "mcp", store.CommentInput{ID: t.ID, Text: in.Note}); err != nil {
					return nil, nil, err
				}
			}
			if t, err = s.Task(t.ID); err != nil {
				return nil, nil, err
			}
			out := taskStatus("Started", t, b) + note
			if of := planOf(t); store.PlanBlocksBuild(of.PlanStatus) {
				out += fmt.Sprintf("\nIts plan %s (of %s) is %s: don't build before a human approves it on the board (get_plan shows the status)", of.PlanID, of.ID, of.PlanStatus)
			}
			return text(out), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "update_progress",
		Description: "Report progress on a task in one call: tick checklist items (done = indexes or text), append new items (add), and post a markdown note as a comment."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in ProgressInput) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			in.ID = id(b, in.ID)
			perms := []string{}
			if len(in.Done)+len(in.Add) > 0 {
				perms = append(perms, "edit")
			}
			if strings.TrimSpace(in.Note) != "" {
				perms = append(perms, "comment")
			}
			if len(perms) == 0 {
				return nil, nil, errors.New("pass a note, done items or new items")
			}
			if err := guard(b, in.ID, perms...); err != nil {
				return nil, nil, err
			}
			t, err := s.Task(in.ID)
			if err != nil {
				return nil, nil, err
			}
			if len(in.Done)+len(in.Add) > 0 {
				edit := func(cl []store.Check) ([]store.Check, error) {
					for _, it := range in.Done {
						i, err := findItem(cl, it)
						if err != nil {
							return nil, err
						}
						cl[i].Done = true
					}
					for _, a := range in.Add {
						if a = strings.TrimSpace(a); a != "" {
							cl = append(cl, store.Check{Text: a})
						}
					}
					return cl, nil
				}
				if t, err = s.UpdateTask(agent, "mcp", store.TaskPatch{ID: t.ID, EditChecklist: edit}); err != nil {
					return nil, nil, err
				}
			}
			if strings.TrimSpace(in.Note) != "" {
				if _, err := s.AddComment(agent, "mcp", store.CommentInput{ID: t.ID, Text: in.Note}); err != nil {
					return nil, nil, err
				}
			}
			return text(taskStatus("Progress on", t, b)), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "finish_task",
		Description: "Hand finished work back: posts your summary (what changed, how it was verified), sets the PR link, and moves the task to review " +
			"(or to the done column when done=true and you have the finish permission). Refuses a parent while any sub-task is open, and a blocked task that was never started."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in FinishInput) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			in.ID = id(b, in.ID)
			if strings.TrimSpace(in.Summary) == "" {
				return nil, nil, errors.New("summary is required: what changed and how it was verified")
			}
			target, ok := store.ColByRole(b.Columns, "review")
			perms := []string{"move", "comment"}
			if in.Done || !ok {
				target, _ = store.DoneColumn(b.Columns)
				perms = []string{"finish", "comment"}
			}
			if in.Link != "" {
				perms = append(perms, "edit")
			}
			if err := noOpenSubs(in.ID); err != nil {
				return nil, nil, err
			}
			if err := guard(b, in.ID, perms...); err != nil {
				if !ok && !in.Done {
					return nil, nil, fmt.Errorf("%w; this board has no review column, so finishing means moving to %s", err, target.Name)
				}
				return nil, nil, err
			}
			t, err := s.Task(in.ID)
			if err != nil {
				return nil, nil, err
			}
			if _, err := canStart(b, t); err != nil { // before anything changes
				return nil, nil, err
			}
			if in.Link != "" {
				if t, err = s.UpdateTask(agent, "mcp", store.TaskPatch{ID: t.ID, Link: &in.Link}); err != nil {
					return nil, nil, err
				}
			}
			if _, err := s.AddComment(agent, "mcp", store.CommentInput{ID: t.ID, Text: in.Summary}); err != nil {
				return nil, nil, err
			}
			if t.Column != target.ID {
				if t, err = s.MoveTask(agent, "mcp", store.MoveInput{ID: t.ID, Column: target.ID}); err != nil {
					return nil, nil, err
				}
			}
			return text(taskStatus("Finished", t, b)), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "close_task",
		Description: "Close a task that won't be done (duplicate, obsolete, out of scope, won't fix): posts your reason as a comment and moves it " +
			"to the closed column (Not planned on new boards). Not for finished work; use finish_task for that. Needs the close permission."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in CloseInput) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			in.ID = id(b, in.ID)
			if strings.TrimSpace(in.Reason) == "" {
				return nil, nil, errors.New("reason is required: why this task won't be done")
			}
			target, ok := store.ClosedColumn(b.Columns)
			if !ok {
				return nil, nil, errors.New("this board has no closed column; a human can set a column's role to Not planned in Settings → Columns")
			}
			if err := guard(b, in.ID, "close", "comment"); err != nil {
				return nil, nil, err
			}
			t, err := s.Task(in.ID)
			if err != nil {
				return nil, nil, err
			}
			if _, err := s.AddComment(agent, "mcp", store.CommentInput{ID: t.ID, Text: "Not planned: " + in.Reason}); err != nil {
				return nil, nil, err
			}
			if t.Column != target.ID {
				if t, err = s.MoveTask(agent, "mcp", store.MoveInput{ID: t.ID, Column: target.ID}); err != nil {
					return nil, nil, err
				}
			}
			return text(taskStatus("Closed", t, b)), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "add_comment", Description: "Add a markdown comment to a task or a story: progress notes, questions for the user, findings. Code blocks, mermaid and svg render in the UI. " +
		"reply_to answers a comment (one level of threads), e.g. a reviewer's comment on a passage of a plan or a story's description."},
		func(ctx context.Context, _ *mcp.CallToolRequest, tin CommentToolInput) (*mcp.CallToolResult, any, error) {
			in := store.CommentInput{ID: tin.ID, Text: tin.Text, ReplyTo: tin.ReplyTo}
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			in.ID = s.PlanTask(id(b, in.ID)) // a plan's comments are added through its lead task
			if err := guard(b, in.ID, "comment"); err != nil {
				return nil, nil, err
			}
			c, err := s.AddComment(agent, "mcp", in)
			if err != nil {
				return nil, nil, err
			}
			at := link + in.ID
			if _, err := s.Story(in.ID); err == nil {
				at = link + "stories/" + in.ID
			}
			return text(fmt.Sprintf("Commented on %s (#%d) · %s", in.ID, c.ID, at)), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "list_plans", Annotations: ro,
		Description: "Plans on this board: id, status, version, title, the tasks each covers and its one-line description, newest first. " +
			"q ranks by BM25 relevance over title, description and body; regex (RE2) filters and shows the matching line; status filters. Then get_plan id."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in PlansInput) (*mcp.CallToolResult, any, error) {
			s.RefreshPlans()
			tasks, err := s.Tasks()
			if err != nil {
				return nil, nil, err
			}
			out, err := listPlans(tasks, in, link)
			if err != nil {
				return nil, nil, err
			}
			return text(out), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "get_plan", Annotations: ro, Description: "The implementation plan of a task (its parent's, for a sub-task without its own), or a plan by its id: markdown, the tasks it covers, status and version, and reviewers' open comments on its passages " +
		"(answer each with add_comment reply_to). Build only when the status is approved: a human approves plans on the board."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in PlanIDInput) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			t, err := s.Task(s.PlanTask(id(b, in.ID)))
			if err != nil {
				return nil, nil, err
			}
			from := ""
			if of := planOf(t); of.ID != t.ID && of.Plan != "" {
				why := "it is a sub-task of " + of.ID
				if of.ID != t.Parent {
					why = "it was added as a step"
				}
				from = fmt.Sprintf("%s has no plan of its own; %s and under this one:\n", t.ID, why)
				t = of
			}
			if t.Plan == "" {
				return text(t.ID + " has no plan · " + link + t.ID), nil, nil
			}
			if t.PlanPath != "" { // the repo file may have moved on
				s.RefreshPlans()
				if t, err = s.Task(t.ID); err != nil {
					return nil, nil, err
				}
			}
			body := t.Plan
			if t.PlanFormat == "html" {
				body = planText(body)
			}
			file := ""
			if t.PlanPath != "" {
				file = " · file " + t.PlanPath
			}
			return text(fmt.Sprintf("%splan %s of %s %q%s: v%d %s%s · %s\n\n%s%s", from, t.PlanID, t.ID, t.Title, covers(t), t.PlanVersion, t.PlanStatus, file, link+t.ID, body, openPassages(t.Comments, "plan", t.PlanVersion, "Revise the plan"))), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "set_plan",
		Description: "Attach or revise a task's implementation plan, or change its status. A task has at most one plan; one plan can cover several tasks: " +
			"tasks=[\"13\",\"14\"] puts them on it too, and they share its version and approval. A plan is markdown/MDX (mermaid and code blocks render on the board) " +
			"or an html-plan-report page (.plan/<task>.plan.html; shown as a page). Pass path to the file in the project (preferred) or body. A new or changed plan becomes a new version with status awaiting: " +
			"a human reviews and approves it on the board; check get_plan before building. Add its steps as sub-tasks or checklist items right after attaching it, before asking for review. implemented needs exactly the approved version; " +
			"when the build departs from it, send the deviation-log edit with status=implemented-deviations in the same call to keep the approval. " +
			"Front matter status: draft, awaiting or superseded is honoured. A plan whose mermaid diagrams won't render is refused with what to fix; " +
			"style advice comes back with the saved version. body=\"\" removes the plan and its sub-tasks nobody has started. Needs the edit permission, and delete when removing a plan deletes sub-tasks."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in store.PlanInput) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			in.ID = id(b, in.ID)
			if err := guard(b, s.PlanTask(in.ID), "edit"); err != nil {
				return nil, nil, err
			}
			for i := range in.Tasks {
				in.Tasks[i] = id(b, in.Tasks[i])
			}
			was := in.ID
			t, err := s.SetPlan(agent, "mcp", in)
			var denied *store.PermError
			if errors.As(err, &denied) {
				s.LogBlocked(agent, denied.Perm, s.PlanTask(was))
			}
			if err != nil {
				return nil, nil, err
			}
			if t.Plan == "" {
				out := "Removed the plan of " + t.ID
				if len(t.RemovedSteps) > 0 {
					out += " and its unstarted sub-tasks " + strings.Join(t.RemovedSteps, ", ")
				}
				if tasks, err := s.Tasks(); err == nil { // the plan lives on, on other tasks
					var steps []string
					for _, k := range tasks {
						if k.Parent == t.ID && k.StepOf != "" {
							steps = append(steps, k.ID+" (of "+k.StepOf+")")
						}
					}
					if len(steps) > 0 {
						out += "; its sub-tasks stay steps of that plan: " + strings.Join(steps, ", ")
					}
				}
				return text(out + " · " + link + t.ID), nil, nil
			}
			out := fmt.Sprintf("Plan %s of %s%s is v%d %s · %s", t.PlanID, t.ID, covers(t), t.PlanVersion, t.PlanStatus, link+t.ID)
			if t.PlanPath != "" {
				out += " · file " + t.PlanPath + " (kept in sync: edit it and the board gets a new version)"
			}
			out += planWork(t)
			if _, w := validators.DiagramProblems(t.Plan); w != "" && !store.IsHTMLPlan(t.Plan) {
				out += "\nDiagram advice (diagrams.md; fix in the next revision):" + w
			}
			return text(out), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "delete_task", Annotations: &mcp.ToolAnnotations{DestructiveHint: new(true)},
		Description: "Permanently delete a task and its comments. Only when the user explicitly asks."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in IDInput) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			tid := id(b, in.ID)
			if err := guard(b, tid, "delete"); err != nil {
				return nil, nil, err
			}
			if err := s.DeleteTask(agent, "mcp", tid); err != nil {
				return nil, nil, err
			}
			return text("Deleted " + tid), nil, nil
		})

	// ---- stories: a story groups tasks (optional), and shows their plans

	storyLine := func(st store.Story, tasks []store.Task, finished map[string]bool) string {
		l := fmt.Sprintf("story %s [%s] %q · %s", st.ID, st.Status, st.Title, store.StoryRollup(tasks, finished))
		if len(st.Labels) > 0 {
			l += " #" + strings.Join(st.Labels, " #")
		}
		return l
	}

	mcp.AddTool(srv, &mcp.Tool{Name: "list_stories", Annotations: ro,
		Description: "Stories on this board, one line each: id, status (set by a human), title and progress (tasks done, plans implemented). Then get_story id."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			stories, err := s.Stories()
			if err != nil {
				return nil, nil, err
			}
			tasks, err := s.Tasks()
			if err != nil {
				return nil, nil, err
			}
			tasksByStory, finished := store.ByStory(tasks), store.Finished(b.Columns)
			lines := make([]string, len(stories))
			for i, st := range stories {
				lines[i] = storyLine(st, tasksByStory[st.ID], finished)
			}
			return text(fmt.Sprintf("%d story(ies)\n%s", len(stories), strings.Join(lines, "\n"))), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "get_story", Annotations: ro,
		Description: "A story: description, progress, its tasks with their plans' status and version (human-only tasks are left out), its comments (with ids for reply_to) " +
			"and reviewers' open comments on passages of the description (revise it with update_story, then answer each with add_comment reply_to). id accepts 9 or KBS-9."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in StoryIDInput) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			st, err := s.Story(id(b, in.ID))
			if err != nil {
				return nil, nil, err
			}
			all, err := s.Tasks()
			if err != nil {
				return nil, nil, err
			}
			tasks := store.ByStory(all)[st.ID]
			var o strings.Builder
			o.WriteString(storyLine(st, tasks, store.Finished(b.Columns)))
			if st.Description != "" {
				o.WriteString("\n\n" + st.Description + "\n")
			}
			fmt.Fprintf(&o, "\n%sstories/%s\ntasks (%d); %s", link, st.ID, len(tasks), urlNote)
			hidden, marks := 0, blockedMarks(b.Columns, all)
			for _, t := range tasks {
				if t.Human { // not yours, as in list_tasks
					hidden++
					continue
				}
				o.WriteString("\n- " + line(t, 0) + marks[t.ID])
			}
			if hidden > 0 {
				fmt.Fprintf(&o, "\n(%d human-only task(s) hidden)", hidden)
			}
			writeComments(&o, store.PlainComments(st.Comments))
			o.WriteString(openPassages(st.Comments, "description", 0, "Revise the description (update_story)"))
			return text(o.String()), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "create_story", InputSchema: agentSchema[store.StoryInput](),
		Description: "Create an empty story: a larger piece of work that groups tasks, and their plans. Check list_stories first. " +
			"Then put tasks in it with create_task / update_task story=<id>. Needs the create permission."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in store.StoryInput) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			if err := guard(b, "", "create"); err != nil {
				return nil, nil, err
			}
			in.Labels = resolveLabels(b.Labels, in.Labels)
			st, err := s.CreateStory(agent, "mcp", in)
			if err != nil {
				return nil, nil, err
			}
			return text(fmt.Sprintf("Created story %s %q · %sstories/%s", st.ID, st.Title, link, st.ID)), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "update_story", InputSchema: agentSchema[store.StoryPatch](),
		Description: "Change a story's title, description or labels. Its status is set by a human on the board; its progress follows its tasks and plans. Needs the edit permission."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in store.StoryPatch) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			if err := guard(b, "", "edit"); err != nil {
				return nil, nil, err
			}
			if in.Labels != nil {
				l := resolveLabels(b.Labels, *in.Labels)
				in.Labels = &l
			}
			in.ID = id(b, in.ID)
			st, err := s.UpdateStory(agent, "mcp", in)
			if err != nil {
				return nil, nil, err
			}
			return text(fmt.Sprintf("Updated story %s %q", st.ID, st.Title)), nil, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "delete_story", Annotations: &mcp.ToolAnnotations{DestructiveHint: new(true)},
		Description: "Delete a story and its comments. Its tasks stay, with their plans, and leave it. " +
			"Only when the user explicitly asks. Needs the delete permission."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in StoryIDInput) (*mcp.CallToolResult, any, error) {
			b, err := meta()
			if err != nil {
				return nil, nil, err
			}
			if err := guard(b, "", "delete"); err != nil {
				return nil, nil, err
			}
			sid := id(b, in.ID)
			if err := s.DeleteStory(agent, "mcp", sid); err != nil {
				return nil, nil, err
			}
			return text("Deleted story " + sid), nil, nil
		})

	// ---- prompts

	srv.AddPrompt(&mcp.Prompt{Name: "plan", Description: "Break a goal into kanban tasks on this board (tasks only; an implementation plan for one task is set_plan and the kanban-plan skill)",
		Arguments: []*mcp.PromptArgument{{Name: "goal", Description: "what you want built or fixed", Required: true}}},
		func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: "Break this into tasks on the kanban board: " +
				req.Params.Arguments["goal"] + "\n\nCall get_board, search list_tasks for related work, then create_tasks with 2–8 small, independently " +
				"shippable tasks (imperative titles, markdown descriptions with acceptance criteria, checklists, existing labels, sensible priorities). Where one can only start after another is finished, link them with blocked_by (an earlier item's title works). " +
				"Reply with the task ids and urls."}}}}, nil
		})
	srv.AddPrompt(&mcp.Prompt{Name: "standup", Description: "Summarise board status: in progress, in review, blocked, next up"},
		func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: "Give me a short standup for this " +
				"kanban board: call get_board and list_tasks, then summarise what is in progress (and by whom), what is waiting in review, anything " +
				"overdue or over its WIP limit, and what next_task suggests. Include task urls."}}}}, nil
		})
	return srv
}

// writeComments appends an item's comments with their ids, for reply_to. Only a task's list holds passage comments
// (get_story leaves them to openPassages), so they quote "the plan".
func writeComments(o *strings.Builder, cs []store.Comment) {
	for _, c := range cs {
		fmt.Fprintf(o, "\n\n-- #%d %s", c.ID, c.Who)
		switch {
		case c.ReplyTo != 0:
			fmt.Fprintf(o, " (reply to #%d)", c.ReplyTo)
		case c.Quote != "":
			o.WriteString(" on the plan")
			if c.Section != "" {
				fmt.Fprintf(o, " [%s]", c.Section)
			}
			fmt.Fprintf(o, " %q", c.Quote)
			if c.Resolved {
				o.WriteString(" (resolved)")
			}
		}
		o.WriteString(":\n" + c.Text)
	}
}

// openPassages lists the open comments on passages of an item's text, with their replies, for get_plan and
// get_story: what a reviewer wants changed, and where. what names the text ("plan", "description"), version is
// the plan's current version (0: the text has no versions) and revise says how to change it.
func openPassages(cs []store.Comment, what string, version int, revise string) string {
	replies := map[int64][]store.Comment{}
	for _, c := range cs {
		if c.ReplyTo != 0 {
			replies[c.ReplyTo] = append(replies[c.ReplyTo], c)
		}
	}
	var o strings.Builder
	n := 0
	for _, c := range cs {
		if c.Quote == "" || c.ReplyTo != 0 || c.Resolved {
			continue
		}
		n++
		sec := ""
		if c.Section != "" {
			sec = "[" + c.Section + "] "
		}
		ver := ""
		if c.PlanVersion != version {
			ver = fmt.Sprintf(" (made on v%d)", c.PlanVersion)
		}
		fmt.Fprintf(&o, "\n- #%d %s%q%s, %s: %s", c.ID, sec, c.Quote, ver, c.Who, oneLine(c.Text))
		for _, r := range replies[c.ID] {
			fmt.Fprintf(&o, "\n  - %s: %s", r.Who, oneLine(r.Text))
		}
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("\n\n---\nOpen comments on passages of this %s (%d). %s for each, then answer with add_comment reply_to=<#id>; a human resolves them on the board:%s", what, n, revise, o.String())
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
