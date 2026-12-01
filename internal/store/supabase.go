package store

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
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

// mirrorPlan copies one task's plan to the sink of mode (or removes it once the plan is gone), in the background.
// Failures are logged, never returned: the board is the source of truth and the next change retries.
func (s *Store) mirrorPlan(mode string, t Task) {
	sink := mirrorSink(mode)
	if sink == nil {
		return
	}
	row := s.planRow(s.projectName(), t)
	go func() {
		var err error
		if t.Plan == "" {
			err = sink.Remove(row)
		} else {
			err = sink.Save([]planRow{row})
		}
		if err != nil {
			log.Printf("mirror plan %s (%s): %v", t.ID, mode, err)
		}
	}()
}

// mirrorAll brings the mirror in line with every plan of this project, in the background: upserts them all and
// removes rows of tasks that no longer have one. For changes SetPlan doesn't see: switching the mirror on, an
// import, a task delete, a sync pull.
// ponytail: re-sends every plan; fine for hundreds, send only changed rows if boards get huge.
func (s *Store) mirrorAll() {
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
	var rows []planRow
	var keep []string
	name := s.projectName()
	for _, t := range tasks {
		if t.Plan != "" {
			rows = append(rows, s.planRow(name, t))
			keep = append(keep, t.ID)
		}
	}
	go func() {
		err := sink.Save(rows)
		if err == nil {
			err = sink.Prune(s.pid, keep)
		}
		if err != nil {
			log.Printf("mirror plans (%s): %v", s.pid, err)
		}
	}()
}

// mirrorPulled runs mirrorAll for every project after a sync pull: pulled rows changed plans without a local write.
func (d *DB) mirrorPulled() {
	ps, err := d.Projects()
	if err != nil {
		return
	}
	for _, p := range ps {
		if s, err := d.Project(p.ID); err == nil {
			s.mirrorAll()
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

func (c *supabaseSink) Remove(r planRow) error {
	req, err := http.NewRequest("DELETE", fmt.Sprintf("%s/rest/v1/%s?project=eq.%s&task_id=eq.%s", c.url, c.table, url.QueryEscape(r.Project), url.QueryEscape(r.TaskID)), nil)
	if err != nil {
		return err
	}
	return c.do(req)
}

// Prune removes the project's rows whose task isn't in keep.
func (c *supabaseSink) Prune(project string, keep []string) error {
	q := "project=eq." + url.QueryEscape(project)
	if len(keep) > 0 {
		ids := make([]string, len(keep))
		for i, id := range keep {
			ids[i] = strconv.Quote(id)
		}
		q += "&task_id=not.in." + url.QueryEscape("("+strings.Join(ids, ",")+")")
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
