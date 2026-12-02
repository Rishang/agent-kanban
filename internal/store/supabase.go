package store

import (
	"bytes"
	"cmp"
	"encoding/json"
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

// PlanStorageSupabase is the planStorage setting that mirrors plans into a Supabase table through its REST
// API, one row per task (the latest version). One-way: the board's database stays the source of truth and
// edits made in Supabase don't come back. Credentials are per machine, from the environment (see README).
// ponytail: Supabase is the only mirror; add a sink interface when a second one (Notion, D1, …) exists.
const PlanStorageSupabase = "supabase"

type supabaseSink struct{ url, key, table string }

// planRow is one task's latest plan: the table's column set.
type planRow struct {
	Project      string    `json:"project"`
	TaskID       string    `json:"task_id"`
	ProjectName  string    `json:"project_name"`
	Title        string    `json:"title"`
	Plan         string    `json:"plan"`
	PlanFormat   string    `json:"plan_format"`
	PlanStatus   string    `json:"plan_status"`
	PlanVersion  int       `json:"plan_version"`
	PlanApproved int       `json:"plan_approved"`
	Updated      time.Time `json:"updated"`
}

var unsetOnce sync.Once // mirror runs after every write: say once that it isn't configured

// mirrorSink is the sink of mode, or nil for modes without a mirror (logged when the mirror isn't configured).
func mirrorSink(mode string) *supabaseSink {
	if mode != PlanStorageSupabase {
		return nil
	}
	u, k := strings.TrimRight(os.Getenv("AGENT_KANBAN_SUPABASE_URL"), "/"), os.Getenv("AGENT_KANBAN_SUPABASE_KEY")
	if u == "" || k == "" {
		unsetOnce.Do(func() {
			log.Printf("plan storage %s: AGENT_KANBAN_SUPABASE_URL and AGENT_KANBAN_SUPABASE_KEY are not set; not mirrored", mode)
		})
		return nil
	}
	return &supabaseSink{u, k, cmp.Or(os.Getenv("AGENT_KANBAN_SUPABASE_TABLE"), "kanban_plans")}
}

func (s *Store) projectName() string {
	var name string
	s.db.QueryRow(`SELECT name FROM projects WHERE id=?`, s.pid).Scan(&name)
	return name
}

func (s *Store) planRow(name string, t Task) planRow {
	return planRow{s.pid, t.ID, name, t.Title, t.Plan, t.PlanFormat, t.PlanStatus, t.PlanVersion, t.PlanApproved, time.UnixMilli(cmp.Or(t.PlanUpdated, t.Updated)).UTC()}
}

// mirror brings the Supabase mirror in line with project pid's plans, in the background; reconcile runs it after
// every write and sync pull. It sends only what changed since its last send: changed plans, and a delete for tasks
// that lost theirs. Its first run in a process, or the first after the mirror was switched on, sends every plan
// and removes the project's other rows. Runs are serialised and read the board when they start, so the last run
// sends the latest state. Failures are logged and the next run sends everything again.
// ponytail: a goroutine and a settings read per write even with the mirror off; check first if writes get hot.
func (d *DB) mirror(pid string) {
	go func() {
		s := &Store{DB: d, pid: pid}
		s.mirrorMu.Lock()
		defer s.mirrorMu.Unlock()
		if s.mirrored == nil {
			s.mirrored = map[string]map[string]planRow{}
		}
		st, err := getSettings(s.db, s.pid)
		if err != nil {
			return
		}
		sink := mirrorSink(st.PlanStorage)
		if sink == nil {
			delete(s.mirrored, s.pid) // off: switching it on again sends everything
			return
		}
		tasks, err := s.Tasks()
		if err != nil {
			return
		}
		sent, known := s.mirrored[s.pid]
		now, name := map[string]planRow{}, s.projectName()
		var changed []planRow
		for _, t := range tasks {
			if t.Plan != "" {
				r := s.planRow(name, t)
				now[t.ID] = r
				if sent[t.ID] != r {
					changed = append(changed, r)
				}
			}
		}
		if err = sink.Save(changed); err == nil {
			// rows whose task has no plan any more: the ones sent before, or on a full send every row the table has
			had := slices.Sorted(maps.Keys(sent))
			if !known {
				had, err = sink.IDs(s.pid)
			}
			gone := slices.DeleteFunc(had, func(id string) bool { _, ok := now[id]; return ok })
			if err == nil && len(gone) > 0 {
				err = sink.Delete(s.pid, gone)
			}
		}
		if err != nil {
			log.Printf("mirror plans (%s): %v", s.pid, err)
			delete(s.mirrored, s.pid)
			return
		}
		s.mirrored[s.pid] = now
	}()
}

// Save upserts rows, keyed by project + task_id.
func (c *supabaseSink) Save(rows []planRow) error {
	if len(rows) == 0 {
		return nil
	}
	body, _ := json.Marshal(rows)
	req, err := http.NewRequest("POST", fmt.Sprintf("%s/rest/v1/%s?on_conflict=project,task_id", c.url, c.table), bytes.NewReader(body))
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
func (c *supabaseSink) IDs(project string) ([]string, error) {
	var ids []string
	for {
		req, err := http.NewRequest("GET", fmt.Sprintf("%s/rest/v1/%s?select=task_id&project=eq.%s&order=task_id&offset=%d",
			c.url, c.table, url.QueryEscape(project), len(ids)), nil)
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
func (c *supabaseSink) Delete(project string, ids []string) error {
	q := "project=eq." + url.QueryEscape(project)
	if ids == nil {
		return c.delete(q)
	}
	for batch := range slices.Chunk(ids, deleteBatch) {
		quoted := make([]string, len(batch))
		for i, id := range batch {
			quoted[i] = strconv.Quote(id)
		}
		if err := c.delete(q + "&task_id=in." + url.QueryEscape("("+strings.Join(quoted, ",")+")")); err != nil {
			return err
		}
	}
	return nil
}

func (c *supabaseSink) delete(query string) error {
	req, err := http.NewRequest("DELETE", fmt.Sprintf("%s/rest/v1/%s?%s", c.url, c.table, query), nil)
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
