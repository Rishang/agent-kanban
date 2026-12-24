package store

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// StorageSupabase is the storage setting that mirrors plans and open tickets into two Supabase tables through
// its REST API, one row per task (a plan's latest version; a ticket as its .yml file reads). One-way: the board's
// database stays the source of truth and edits made in Supabase don't come back. Credentials are per machine,
// from the environment (see README).
// ponytail: Supabase is the only mirror; add a sink interface when a second one (Notion, D1, …) exists.
const StorageSupabase = "supabase"

type supabaseSink struct{ url, key, plans, tickets string }

// planRow is one task's latest plan: the plans table's column set.
type planRow struct {
	Project      string    `json:"project"`
	TaskID       string    `json:"task_id"`
	ProjectName  string    `json:"project_name"`
	Title        string    `json:"title"`
	Story        string    `json:"story"` // the plan's task's story; empty when it has none
	Plan         string    `json:"plan"`
	PlanFormat   string    `json:"plan_format"`
	PlanStatus   string    `json:"plan_status"`
	PlanVersion  int       `json:"plan_version"`
	PlanApproved int       `json:"plan_approved"`
	Updated      time.Time `json:"updated"`
}

// ticketRow is one open ticket: the tickets table's column set. Ticket is the YAML of its ticket file.
type ticketRow struct {
	Project     string    `json:"project"`
	TaskID      string    `json:"task_id"`
	ProjectName string    `json:"project_name"`
	Title       string    `json:"title"`
	Story       string    `json:"story"`
	Ticket      string    `json:"ticket"`
	Updated     time.Time `json:"updated"`
}

var unsetOnce sync.Once // mirror runs after every write: say once that it isn't configured

// supabaseConfig reads the mirror's settings from the environment (~/.config/agent-kanban/.env); an error says
// what is missing, so the board can refuse the Supabase mode until it is set up.
func supabaseConfig() (*supabaseSink, error) {
	u, k := strings.TrimRight(os.Getenv("AGENT_KANBAN_SUPABASE_URL"), "/"), os.Getenv("AGENT_KANBAN_SUPABASE_KEY")
	if u == "" || k == "" {
		return nil, errors.New("add the Supabase URL and key in Settings → Data → Setup (AGENT_KANBAN_SUPABASE_URL and _KEY in .env)")
	}
	c := &supabaseSink{u, k, cmp.Or(os.Getenv("AGENT_KANBAN_SUPABASE_TABLE"), "kanban_plans"),
		cmp.Or(os.Getenv("AGENT_KANBAN_SUPABASE_TICKETS_TABLE"), "kanban_tickets")}
	if c.plans == c.tickets {
		return nil, fmt.Errorf("plans and tickets both use Supabase table %s; set AGENT_KANBAN_SUPABASE_TICKETS_TABLE to another table", c.plans)
	}
	return c, nil
}

// mirrorSink is the sink of mode, or nil for modes without a mirror (logged when the mirror isn't configured).
func mirrorSink(mode string) *supabaseSink {
	if mode != StorageSupabase {
		return nil
	}
	c, err := supabaseConfig()
	if err != nil {
		unsetOnce.Do(func() { log.Printf("storage %s: %v; not mirrored", mode, err) })
		return nil
	}
	return c
}

// mirrorRetry is how long a table whose send failed (no such table, wrong key, offline) is left alone: changes
// meanwhile don't try it, and a run after mirrorRetry sends it in full, so a missing table costs one full send
// and one log line a minute, not one per write, and the last change before a quiet spell still arrives.
const mirrorRetry = time.Minute

func (s *Store) projectName() string {
	var name string
	s.db.QueryRow(`SELECT name FROM projects WHERE id=?`, s.pid).Scan(&name)
	return name
}

func (s *Store) planRow(name string, t Task) planRow {
	return planRow{s.pid, t.ID, name, t.Title, t.Story, t.Plan, t.PlanFormat, t.PlanStatus, t.PlanVersion, t.PlanApproved, time.UnixMilli(cmp.Or(t.PlanUpdated, t.Updated)).UTC()}
}

// mirrorRows is what the mirror should hold for the project now: table → task id → row as JSON. A table that
// can't be read is left out and err says why, so a ticket that fails to render doesn't hold back the plans.
func (s *Store) mirrorRows(sink *supabaseSink) (map[string]map[string]string, error) {
	tasks, err := getTasks(s.db, s.pid, nil)
	if err != nil {
		return nil, err
	}
	name := s.projectName()
	plans, latest := map[string]string{}, map[string]int64{} // latest: a ticket's newest change, its sub-tasks' included
	for _, t := range tasks {
		if t.Plan != "" {
			b, _ := json.Marshal(s.planRow(name, t))
			plans[t.ID] = string(b)
		}
		latest[t.ID] = max(latest[t.ID], t.Updated, t.PlanUpdated)
		if t.Parent != "" {
			latest[t.Parent] = max(latest[t.Parent], t.Updated)
		}
	}
	rows := map[string]map[string]string{sink.plans: plans}
	files, err := renderTickets(s.db, s.pid)
	if err != nil {
		return rows, err
	}
	tickets := map[string]string{}
	for _, t := range tasks {
		if f, ok := files[t.ID+".yml"]; ok {
			b, _ := json.Marshal(ticketRow{s.pid, t.ID, name, t.Title, t.Story, string(f), time.UnixMilli(latest[t.ID]).UTC()})
			tickets[t.ID] = string(b)
		}
	}
	rows[sink.tickets] = tickets
	return rows, nil
}

// mirror brings the Supabase mirror in line with project pid's plans and open tickets, in the background; reconcile
// runs it after every write and sync pull. Per table it sends only what changed since its last send: changed rows,
// and a delete for tasks that lost theirs (no plan any more; ticket done, closed or gone). Its first run in a process,
// or the first after the mirror was switched on, sends every row and removes the project's other rows. Runs are
// serialised and read the board when they start, so the last run sends the latest state. Failures are logged and
// the next run after mirrorRetry sends that table again in full.
// ponytail: a goroutine and a settings read per write even with the mirror off; check first if writes get hot.
func (d *DB) mirror(pid string) {
	go func() {
		s := &Store{DB: d, pid: pid}
		s.mirrorMu.Lock()
		defer s.mirrorMu.Unlock()
		if s.mirrored == nil {
			s.mirrored, s.mirrorFailed = map[string]map[string]string{}, map[string]time.Time{}
		}
		st, err := getSettings(s.db, s.pid)
		if err != nil {
			return
		}
		sink := mirrorSink(st.Storage)
		if sink == nil {
			// off: switching it on again sends everything, at once
			ours := func(k string, _ map[string]string) bool { return strings.HasPrefix(k, s.pid+"/") }
			maps.DeleteFunc(s.mirrored, ours)
			maps.DeleteFunc(s.mirrorFailed, func(k string, _ time.Time) bool { return ours(k, nil) })
			return
		}
		rows, rowsErr := s.mirrorRows(sink)
		for _, table := range []string{sink.plans, sink.tickets} {
			key := s.pid + "/" + table
			if time.Since(s.mirrorFailed[key]) < mirrorRetry {
				continue // the run scheduled at its failure sends it
			}
			sent, known := s.mirrored[key]
			now, ok := rows[table]
			err := rowsErr
			if ok {
				err = sink.sync(table, s.pid, sent, known, now)
			}
			if err != nil {
				log.Printf("mirror %s (%s): %v (retried in %s)", table, s.pid, err, mirrorRetry)
				delete(s.mirrored, key)
				s.mirrorFailed[key] = time.Now()
				time.AfterFunc(mirrorRetry, func() { d.mirror(pid) }) // ponytail: one timer per failure; a closed DB makes the run a no-op
				continue
			}
			s.mirrored[key] = now
			delete(s.mirrorFailed, key)
		}
	}()
}

// unmirror removes a deleted project's rows from the mirror, in the background.
// ponytail: tried once; if it fails, the log says which project's rows are left to delete by hand.
func (d *DB) unmirror(pid, storage string) {
	sink := mirrorSink(storage)
	if sink == nil {
		return
	}
	go func() {
		d.mirrorMu.Lock() // after a mirror run still sending this project
		defer d.mirrorMu.Unlock()
		for _, table := range []string{sink.plans, sink.tickets} {
			delete(d.mirrored, pid+"/"+table)
			if err := sink.Delete(table, pid, nil); err != nil {
				log.Printf("mirror %s: rows of deleted project %s not removed: %v", table, pid, err)
			}
		}
	}()
}

// sync upserts the rows of now that differ from sent, then deletes the project's rows that now lacks: the ones
// sent before or, when sent isn't known, every row the table holds.
func (c *supabaseSink) sync(table, project string, sent map[string]string, known bool, now map[string]string) error {
	var changed []json.RawMessage
	for id, r := range now {
		if sent[id] != r {
			changed = append(changed, json.RawMessage(r))
		}
	}
	if err := c.Save(table, changed); err != nil {
		return err
	}
	had := slices.Sorted(maps.Keys(sent))
	if !known {
		var err error
		if had, err = c.IDs(table, project); err != nil {
			return err
		}
	}
	gone := slices.DeleteFunc(had, func(id string) bool { _, ok := now[id]; return ok })
	if len(gone) == 0 {
		return nil
	}
	return c.Delete(table, project, gone)
}

// Save upserts rows, keyed by project + task_id.
func (c *supabaseSink) Save(table string, rows []json.RawMessage) error {
	if len(rows) == 0 {
		return nil
	}
	body, _ := json.Marshal(rows)
	req, err := http.NewRequest("POST", fmt.Sprintf("%s/rest/v1/%s?on_conflict=project,task_id", c.url, table), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Prefer", "resolution=merge-duplicates,return=minimal")
	return c.do(req, nil)
}

// deleteBatch is how many task ids go in one delete. The ids travel in the URL, and a Supabase gateway refuses
// URLs from about 2,000 ids (30 KB; measured on self-hosted); 200 keeps a request near 3 KB.
const deleteBatch = 200

// IDs lists the task ids the table holds for project. The server caps the rows of one response
// (PGRST_DB_MAX_ROWS, 1000 by default), so it reads page after page until one comes back empty.
func (c *supabaseSink) IDs(table, project string) ([]string, error) {
	var ids []string
	for {
		req, err := http.NewRequest("GET", fmt.Sprintf("%s/rest/v1/%s?select=task_id&project=eq.%s&order=task_id&offset=%d",
			c.url, table, url.QueryEscape(project), len(ids)), nil)
		if err != nil {
			return nil, err
		}
		var page []struct {
			TaskID string `json:"task_id"`
		}
		if err := c.do(req, &page); err != nil {
			return nil, err
		}
		if len(page) == 0 {
			return ids, nil
		}
		for _, r := range page {
			ids = append(ids, r.TaskID)
		}
	}
}

// Delete removes the project's rows of these task ids, deleteBatch at a time; nil ids removes every row of the project.
func (c *supabaseSink) Delete(table, project string, ids []string) error {
	q := "project=eq." + url.QueryEscape(project)
	if ids == nil {
		return c.delete(table, q)
	}
	for batch := range slices.Chunk(ids, deleteBatch) {
		quoted := make([]string, len(batch))
		for i, id := range batch {
			quoted[i] = strconv.Quote(id)
		}
		if err := c.delete(table, q+"&task_id=in."+url.QueryEscape("("+strings.Join(quoted, ",")+")")); err != nil {
			return err
		}
	}
	return nil
}

func (c *supabaseSink) delete(table, query string) error {
	req, err := http.NewRequest("DELETE", fmt.Sprintf("%s/rest/v1/%s?%s", c.url, table, query), nil)
	if err != nil {
		return err
	}
	return c.do(req, nil)
}

var supabaseHTTP = &http.Client{Timeout: 15 * time.Second}

// do sends req with the key and, when out isn't nil, decodes the JSON response into it.
func (c *supabaseSink) do(req *http.Request, out any) error {
	req.Header.Set("apikey", c.key)
	req.Header.Set("Authorization", "Bearer "+c.key)
	resp, err := supabaseHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("supabase %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}
