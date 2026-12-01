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

// mirrorSink is the sink of mode, or nil for modes without a mirror (logged when the mirror isn't configured).
func mirrorSink(mode string) *supabaseSink {
	if mode != PlanStorageSupabase {
		return nil
	}
	u, k := strings.TrimRight(os.Getenv("AGENT_KANBAN_SUPABASE_URL"), "/"), os.Getenv("AGENT_KANBAN_SUPABASE_KEY")
	if u == "" || k == "" {
		log.Printf("plan storage %s: AGENT_KANBAN_SUPABASE_URL and AGENT_KANBAN_SUPABASE_KEY are not set; not mirrored", mode)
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

// mirror brings the Supabase mirror in line with this project's plans, in the background. It sends only what
// changed since its last send: changed plans, and a delete for tasks that lost theirs (a plan removed, a task
// deleted, an import, a sync pull). Its first run in a process, or one with full (the mirror was just switched on),
// sends every plan and removes the project's other rows. Runs are serialised and read the board when they start,
// so the last run sends the latest state. Failures are logged and the next run sends everything again.
func (s *Store) mirror(full bool) {
	go func() {
		s.mirrorMu.Lock()
		defer s.mirrorMu.Unlock()
		if s.mirrored == nil {
			s.mirrored = map[string]map[string]planRow{}
		}
		if full {
			delete(s.mirrored, s.pid)
		}
		st, err := getSettings(s.db, s.pid)
		if err != nil {
			return
		}
		sink := mirrorSink(st.PlanStorage)
		if sink == nil {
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
			if !known {
				err = sink.Delete(s.pid, "not.in", slices.Sorted(maps.Keys(now)))
			} else if gone := slices.DeleteFunc(slices.Sorted(maps.Keys(sent)), func(id string) bool { _, ok := now[id]; return ok }); len(gone) > 0 {
				err = sink.Delete(s.pid, "in", gone)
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

// mirrorPulled runs mirror for every project after a sync pull: pulled rows changed plans without a local write.
func (d *DB) mirrorPulled() {
	ps, err := d.Projects()
	if err != nil {
		return
	}
	for _, p := range ps {
		if s, err := d.Project(p.ID); err == nil {
			s.mirror(false)
		}
	}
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
	return c.do(req)
}

// Delete removes the project's rows whose task_id is "in" ids, or "not.in" them (no ids: every row).
func (c *supabaseSink) Delete(project, op string, ids []string) error {
	q := "project=eq." + url.QueryEscape(project)
	if len(ids) > 0 {
		quoted := make([]string, len(ids))
		for i, id := range ids {
			quoted[i] = strconv.Quote(id)
		}
		q += "&task_id=" + op + "." + url.QueryEscape("("+strings.Join(quoted, ",")+")")
	}
	req, err := http.NewRequest("DELETE", fmt.Sprintf("%s/rest/v1/%s?%s", c.url, c.table, q), nil)
	if err != nil {
		return err
	}
	return c.do(req)
}

var supabaseHTTP = &http.Client{Timeout: 15 * time.Second}

func (c *supabaseSink) do(req *http.Request) error {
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
	return nil
}
