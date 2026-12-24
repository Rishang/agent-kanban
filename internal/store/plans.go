package store

import (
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

type PlanInput struct {
	ID     string  `json:"id" jsonschema:"task id"`
	Path   string  `json:"path,omitempty" jsonschema:"plan file inside the project folder (relative or absolute): .md/.mdx, or an html-plan-report page (its _assets are inlined); cheaper than body for long plans"`
	Body   *string `json:"body,omitempty" jsonschema:"the plan as markdown, MDX or a standalone HTML page instead of path (replaces the old one; empty string removes the plan)"`
	Status string  `json:"status,omitempty" jsonschema:"draft, awaiting, implemented, implemented-deviations or superseded (approved is set by a human on the board)"`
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

// SetPlan writes a task's plan and/or its status. A new body bumps the version and, unless a status is given,
// asks for review again (awaiting). Only the UI may approve: an agent can't sign off its own plan.
// With storage = files the plan is also a file in the repo (see planfile.go), written in the same transaction.
func (s *Store) SetPlan(who, via string, in PlanInput) (t Task, err error) {
	undo := func() {} // puts the plan file back when the write is not saved, or is retried
	err = s.write(who, via, func(tx *sql.Tx) (Event, error) {
		undo()
		undo = func() {}
		in := in // a retried write (Postgres) must start from the caller's input, not the last attempt's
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
		linked := t.PlanPath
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
				t.PlanPath = rel // linked: later edits to the file come back as new versions
			}
		}
		status := strings.ToLower(strings.TrimSpace(in.Status))
		if in.Body == nil && status == "" {
			return Event{}, errors.New("give body, status or both")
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
			// Remove; a linked file is left alone, only unlinked. plan_version is kept, so a later plan on the task
			// continues the numbering: comments made on the old versions still say which version they were about.
			if body == "" {
				_, err := tx.Exec(`UPDATE tasks SET plan='',plan_status='',plan_path='',plan_approved=0,plan_updated=0,updated=? WHERE project=? AND id=?`, time.Now().UnixMilli(), s.pid, t.ID)
				t.Plan, t.PlanStatus, t.PlanPath, t.PlanApproved, t.PlanUpdated = "", "", "", 0, 0
				return Event{Action: "removed the plan of", TaskID: t.ID}, err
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
		if !changed && !statusChanged && (in.Path == "" || t.PlanPath == linked) {
			return Event{}, nil // nothing to do: no event
		}
		t.PlanStatus, t.Updated = status, time.Now().UnixMilli()
		t.PlanUpdated = t.Updated
		if _, err := tx.Exec(`UPDATE tasks SET plan=?,plan_status=?,plan_version=?,plan_path=?,plan_approved=?,plan_updated=?,updated=? WHERE project=? AND id=?`,
			t.Plan, t.PlanStatus, t.PlanVersion, t.PlanPath, t.PlanApproved, t.PlanUpdated, t.Updated, s.pid, t.ID); err != nil {
			return Event{}, err
		}
		if files && t.PlanPath != "" && dir != "" { // no checkout here: the machine with one writes it in reconcile
			undo = planFileUndo(dir, t.PlanPath, func() {
				err = writePlanFile(dir, t.PlanPath, t.Plan, t.PlanStatus, t.Story, !changed || via == "file" || in.Path != "")
			})
			if err != nil {
				return Event{}, fmt.Errorf("write %s: %w", t.PlanPath, err)
			}
		}
		if !changed && !statusChanged {
			return Event{Action: "linked the plan of", TaskID: t.ID, Detail: t.PlanPath}, nil
		}
		detail := fmt.Sprintf("v%d · %s", t.PlanVersion, status)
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
	rows, err := s.db.Query(`SELECT id,plan_path,plan FROM tasks WHERE project=? AND plan_path<>''`, s.pid)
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
		key := s.pid + "|" + l.path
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
	for _, t := range tasks {
		if t.Plan == "" || IsHTMLPlan(t.Plan) {
			continue
		}
		// ponytail: reads every linked plan file on each write to catch a story move or a hand edit; track the
		// story each file was written with if plan counts get large.
		if t.PlanPath != "" { // linked: its front matter shows the task's story (it may have moved)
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
		if err := d.link(pid, t.ID, rel); err != nil {
			log.Printf("link %s to %s: %v", t.ID, rel, err)
		}
	}
}

// link records a plan file on its task in its own transaction, committed through the adapter so an object
// store uploads it too (d.db alone is only the in-memory copy there). Callers hold d.mu.
func (d *DB) link(pid, id, rel string) error {
	tx, err := d.begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE tasks SET plan_path=? WHERE project=? AND id=?`, rel, pid, id); err != nil {
		return err
	}
	return d.commit(tx, pid)
}
