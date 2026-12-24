package store

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Comments hang off an item: a task, a plan or a story. All take their ids from the project's one counter, so the
// comments table's task_id names any of them without ambiguity. A passage comment quotes the item's text: a plan,
// or a story's description. A plan's threads show on every task on it (Task.Comments), so callers name the task.

type Comment struct {
	ID   int64  `json:"id"`
	Who  string `json:"who"`
	Text string `json:"text"`
	T    int64  `json:"t"`
	Anchor
	ReplyTo  int64 `json:"replyTo,omitempty"`  // the comment this answers (one level: always a top-level comment)
	Resolved bool  `json:"resolved,omitempty"` // a human marked the point handled (top-level comments)
}

// Anchor ties a comment to a passage of a task's plan or a story's description: the selected text with a little
// context on each side (a web-annotation "text quote" anchor), the ## section it was in and, on a plan, the plan
// version it was made on. The board finds the passage again after a change, or shows the comment as outdated.
type Anchor struct {
	Quote       string `json:"quote,omitempty"`
	Prefix      string `json:"prefix,omitempty"`
	Suffix      string `json:"suffix,omitempty"`
	Section     string `json:"section,omitempty"`
	PlanVersion int    `json:"planVersion,omitempty"` // 0 on a story: its description has no versions
}

type CommentInput struct {
	ID      string  `json:"id" jsonschema:"task or story id"`
	Text    string  `json:"text" jsonschema:"markdown comment"`
	ReplyTo int64   `json:"reply_to,omitempty"` // the comment this answers (MCP: CommentToolInput)
	Anchor  *Anchor `json:"anchor,omitempty"`   // board only: the passage of the plan or story description the comment is about
}

// commentCols is the column list scanComment reads, after task_id when a query selects it.
const commentCols = `id,who,text,t,quote,prefix,suffix,section,plan_version,reply_to,resolved`

func scanComment(r interface{ Scan(...any) error }, extra ...any) (c Comment, err error) {
	err = r.Scan(append(extra, &c.ID, &c.Who, &c.Text, &c.T, &c.Quote, &c.Prefix, &c.Suffix, &c.Section, &c.PlanVersion, &c.ReplyTo, &c.Resolved)...)
	return
}

// itemComments is one item's comments, oldest first; never nil. A task's include those of its plan (plan, or "").
func itemComments(q querier, pid, id, plan string) ([]Comment, error) {
	rows, err := q.Query(`SELECT `+commentCols+` FROM comments WHERE project=? AND task_id IN (?,?) ORDER BY id`, pid, id, plan)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Comment{}
	for rows.Next() {
		c, err := scanComment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// commentsByItem is every comment of the project by item id, oldest first.
func commentsByItem(q querier, pid string) (map[string][]Comment, error) {
	rows, err := q.Query(`SELECT task_id,`+commentCols+` FROM comments WHERE project=? ORDER BY id`, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]Comment{}
	for rows.Next() {
		var id string
		c, err := scanComment(rows, &id)
		if err != nil {
			return nil, err
		}
		out[id] = append(out[id], c)
	}
	return out, rows.Err()
}

// commentsOf is itemComments from cm (commentsByItem); never nil, the UI maps over it.
func commentsOf(cm map[string][]Comment, id, plan string) []Comment {
	out := append([]Comment{}, cm[id]...)
	if ps := cm[plan]; plan != "" && len(ps) > 0 {
		out = append(out, ps...)
		slices.SortFunc(out, func(a, b Comment) int { return cmp.Compare(a.ID, b.ID) })
	}
	return out
}

// PlainComments leaves out the passage threads: each passage comment and its replies.
func PlainComments(cs []Comment) []Comment {
	passage := map[int64]bool{}
	var out []Comment
	for _, c := range cs {
		if c.Quote != "" && c.ReplyTo == 0 {
			passage[c.ID] = true
		} else if !passage[c.ReplyTo] {
			out = append(out, c)
		}
	}
	return out
}

// subject is what a comment is on: a task or a story, as AddComment, ResolveComment and DeleteComment need it.
type subject struct {
	id      string
	story   bool   // a story; else a task
	plan    string // the plan the task is on, or "": its passage threads belong to the plan
	text    string // what a passage comment quotes: the task's plan, the story's description
	version int    // the plan's version; 0 on a story
}

// what names the text a passage comment quotes, for messages.
func (sj subject) what() string {
	if sj.story {
		return "description"
	}
	return "plan"
}

// findSubject looks up the task or story id names; a plan's id names its lead task.
func (s *Store) findSubject(q querier, id string) (subject, error) {
	id, err := planTask(q, s.pid, id)
	if err != nil {
		return subject{}, err
	}
	sj := subject{id: id}
	err = q.QueryRow(`SELECT coalesce(p.id,''),coalesce(p.body,''),coalesce(p.version,0) FROM tasks t LEFT JOIN plans p ON p.project=t.project AND p.id=t.plan_id
		WHERE t.project=? AND t.id=?`, s.pid, id).Scan(&sj.plan, &sj.text, &sj.version)
	if errors.Is(err, sql.ErrNoRows) {
		sj = subject{id: id, story: true}
		err = q.QueryRow(`SELECT descr FROM stories WHERE project=? AND id=?`, s.pid, id).Scan(&sj.text)
		if errors.Is(err, sql.ErrNoRows) {
			err = fmt.Errorf("task or story %q not found", id)
		}
	}
	return sj, err
}

// touch bumps the subject's updated time after a change to its comments. A plan's comments show on every task on it.
func (s *Store) touch(tx *sql.Tx, sj subject) error {
	if sj.story {
		_, err := tx.Exec(`UPDATE stories SET updated=? WHERE project=? AND id=?`, time.Now().UnixMilli(), s.pid, sj.id)
		return err
	}
	_, err := tx.Exec(`UPDATE tasks SET updated=? WHERE project=? AND (id=? OR (plan_id<>'' AND plan_id=?))`, time.Now().UnixMilli(), s.pid, sj.id, sj.plan)
	return err
}

// AddComment adds a comment to a task or a story: a reply (reply_to), a passage comment (anchor, board only)
// or a plain one.
func (s *Store) AddComment(who, via string, in CommentInput) (c Comment, err error) {
	err = s.write(who, via, func(tx *sql.Tx) (Event, error) {
		if strings.TrimSpace(in.Text) == "" {
			return Event{}, errors.New("comment text is required")
		}
		sj, err := s.findSubject(tx, in.ID)
		if err != nil {
			return Event{}, err
		}
		c = Comment{Who: who, Text: in.Text, T: time.Now().UnixMilli()}
		on := sj.id // the item the comment is stored on
		if in.ReplyTo != 0 {
			var thread int64
			err := tx.QueryRow(`SELECT reply_to,task_id FROM comments WHERE project=? AND task_id IN (?,?) AND id=?`, s.pid, sj.id, sj.plan, in.ReplyTo).Scan(&thread, &on)
			if errors.Is(err, sql.ErrNoRows) {
				return Event{}, fmt.Errorf("comment %d not found on %s", in.ReplyTo, sj.id)
			}
			if err != nil {
				return Event{}, err
			}
			if c.ReplyTo = thread; c.ReplyTo == 0 { // one level: a reply to a reply joins the same thread
				c.ReplyTo = in.ReplyTo
			}
		} else if in.Anchor != nil {
			if sj.text == "" {
				return Event{}, fmt.Errorf("%s has no %s to comment on", sj.id, sj.what())
			}
			if c.Anchor, err = cleanAnchor(*in.Anchor); err != nil {
				return Event{}, err
			}
			c.PlanVersion = sj.version // the version on screen when it was made
			on = cmp.Or(sj.plan, sj.id)
		}
		if c.ID, err = s.insertComment(tx, on, c); err != nil {
			return Event{}, err
		}
		e := Event{Action: "commented on", TaskID: sj.id, CommentID: c.ID, Text: in.Text, Quote: c.Quote}
		if on != sj.id {
			if e.AlsoOn, err = otherPlanTasks(tx, s.pid, sj.plan, sj.id); err != nil {
				return Event{}, err
			}
		}
		return e, s.touch(tx, sj)
	})
	return
}

func (s *Store) insertComment(tx *sql.Tx, itemID string, c Comment) (int64, error) {
	// Ids are never reused, even after a delete: a client's reply_to or an @mention watcher's last-seen id
	// must not land on a different comment. SQLite's rowid would hand the newest deleted id out again, so
	// the next id is past both the current max and the high-water mark in meta. Writes are serialised, so
	// this read-then-insert can't race.
	var id int64
	err := tx.QueryRow(`SELECT coalesce(max(v),0) FROM (SELECT max(id) AS v FROM comments UNION ALL SELECT CAST(value AS BIGINT) FROM meta WHERE key=?) t`, boardMeta).Scan(&id)
	if err != nil {
		return 0, err
	}
	id++
	if _, err := tx.Exec(`INSERT INTO comments(id,project,task_id,who,text,t,quote,prefix,suffix,section,plan_version,reply_to,resolved) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, s.pid, itemID, c.Who, c.Text, c.T, c.Quote, c.Prefix, c.Suffix, c.Section, c.PlanVersion, c.ReplyTo, c.Resolved); err != nil {
		return 0, err
	}
	return id, putMeta(tx, boardMeta, id)
}

// importComments adds an imported item's comments with new ids, keeping each reply on its thread.
func (s *Store) importComments(tx *sql.Tx, itemID string, cs []Comment) error {
	ids := map[int64]int64{} // exported comment id → new id
	for _, c := range cs {
		old := c.ID
		c.ReplyTo = ids[c.ReplyTo]
		id, err := s.insertComment(tx, itemID, c)
		if err != nil {
			return err
		}
		ids[old] = id
	}
	return nil
}

// cleanAnchor normalises a passage anchor: whitespace collapsed, quote at most 500 characters, context 64.
func cleanAnchor(a Anchor) (Anchor, error) {
	norm := func(s string, n int, tail bool) string {
		r := []rune(strings.Join(strings.Fields(s), " "))
		if len(r) <= n {
			return string(r)
		}
		if tail {
			return string(r[len(r)-n:])
		}
		return string(r[:n])
	}
	q := strings.Join(strings.Fields(a.Quote), " ")
	if q == "" {
		return Anchor{}, errors.New("anchor needs the quoted text")
	}
	if utf8.RuneCountInString(q) > 500 {
		return Anchor{}, errors.New("the selected passage is too long (500 characters at most): select less")
	}
	return Anchor{Quote: q, Prefix: norm(a.Prefix, 64, true), Suffix: norm(a.Suffix, 64, false), Section: norm(a.Section, 200, false)}, nil
}

// ResolveComment marks a top-level comment handled, or open again. Only people on the board resolve: an agent
// answers with a reply instead, so it can't close a reviewer's point it only partly fixed.
func (s *Store) ResolveComment(who, via, itemID string, id int64, resolved bool) error {
	if via != "ui" {
		return errors.New("only people on the board resolve comments; reply instead (add_comment reply_to)")
	}
	return s.write(who, via, func(tx *sql.Tx) (Event, error) {
		sj, err := s.findSubject(tx, itemID)
		if err != nil {
			return Event{}, err
		}
		res, err := tx.Exec(`UPDATE comments SET resolved=? WHERE project=? AND task_id IN (?,?) AND id=? AND reply_to=0`, resolved, s.pid, sj.id, sj.plan, id)
		if err != nil {
			return Event{}, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return Event{}, fmt.Errorf("comment %d not found on %s (replies can't be resolved)", id, itemID)
		}
		action := "resolved a comment on"
		if !resolved {
			action = "reopened a comment on"
		}
		return Event{Action: action, TaskID: sj.id, Detail: fmt.Sprint("#", id)}, s.touch(tx, sj)
	})
}

// DeleteComment removes a comment, and its replies when it starts a thread. People on the board only: agents
// can't remove what a reviewer wrote.
func (s *Store) DeleteComment(who, via, itemID string, id int64) error {
	if via != "ui" {
		return errors.New("only people on the board delete comments")
	}
	return s.write(who, via, func(tx *sql.Tx) (Event, error) {
		sj, err := s.findSubject(tx, itemID)
		if err != nil {
			return Event{}, err
		}
		res, err := tx.Exec(`DELETE FROM comments WHERE project=? AND task_id IN (?,?) AND (id=? OR reply_to=?)`, s.pid, sj.id, sj.plan, id, id)
		if err != nil {
			return Event{}, err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return Event{}, fmt.Errorf("comment %d not found on %s", id, itemID)
		}
		detail := fmt.Sprint("#", id)
		if replies := n - 1; replies == 1 {
			detail += " and its reply"
		} else if replies > 1 {
			detail += fmt.Sprintf(" and %d replies", replies)
		}
		return Event{Action: "deleted a comment on", TaskID: sj.id, Detail: detail}, s.touch(tx, sj)
	})
}
