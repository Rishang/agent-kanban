// Canonical state: the board as versioned JSON documents, the one format every storage adapter speaks.
// There is one document per project (its rows in projects, columns, labels, tasks, comments, events,
// plus its settings and task counter from meta), and one for the shared members table.
// Rows are copied column by column with their original ids, so an export → import round trip is exact.
// That keeps comment ids, reply_to links and event ids stable when a board moves between backends.
// The object adapter (replica.go) stores these documents in a bucket; `agent-kanban state` (cmd) migrates with them.
package store

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
)

// StateVersion is bumped when the document shape changes; ImportState refuses newer versions.
// 2: stories and plans as items of their own (their tables, tasks.story, tasks.plan_id and tasks.step_of); an older agent-kanban refuses these documents.
// 3: links between tasks (tasks.blocked_by). v0.5.0 was released with 2, so it and older servers open an S3 or folder board
// written by this one read-only, and can't load its version 3 documents: they keep such a project as it was, or don't show it after a restart.
const StateVersion = 3

// State is one canonical document: a project's rows (Project set) or the members table (Project "").
type State struct {
	Version int                         `json:"version"`
	Project string                      `json:"project,omitempty"`
	Rows    map[string][]map[string]any `json:"rows"` // table → rows, each row column → value
}

// projectTables lists each table holding a project's rows, with the column that names the project.
// order is a stable sort by key, so the same board always exports the same bytes (no rowid in Postgres).
var projectTables = []struct{ name, col, order string }{
	{"projects", "id", "id"}, {"columns", "project", "pos,id"}, {"labels", "project", "pos,name"},
	{"stories", "project", "id"}, {"plans", "project", "id"}, {"tasks", "project", "id"}, {"comments", "project", "id"}, {"events", "project", "id"},
}

// projectMeta is the meta keys that belong to project pid: its settings and task-number counter.
func projectMeta(pid string) []any { return []any{"settings:" + pid, "seq:" + pid} }

// ExportState returns the members document followed by one document per project.
func (d *DB) ExportState() ([]State, error) { return exportDocs(d.db, nil) }

// exportDocs is the members document followed by the documents of pids (every project when pids is nil),
// as q sees the board: the database, or a write's open transaction.
func exportDocs(q querier, pids []string) ([]State, error) {
	if pids == nil {
		ids, err := dumpRows(q, `SELECT id FROM projects ORDER BY id`)
		if err != nil {
			return nil, err
		}
		for _, r := range ids {
			pids = append(pids, r["id"].(string))
		}
	}
	m, err := exportMembers(q)
	if err != nil {
		return nil, err
	}
	out := []State{m}
	for _, pid := range pids {
		s, err := exportProject(q, pid)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// boardMeta is the meta key of the members document: the comment-id high-water mark, global like comment
// ids, so a board rebuilt from its documents never hands out a deleted comment's id again.
const boardMeta = "comment_id"

func exportMembers(q querier) (State, error) {
	s := State{Version: StateVersion, Rows: map[string][]map[string]any{}}
	var err error
	if s.Rows["members"], err = dumpRows(q, `SELECT * FROM members ORDER BY pos,name`); err != nil {
		return s, err
	}
	s.Rows["meta"], err = dumpRows(q, `SELECT * FROM meta WHERE key=?`, boardMeta)
	return s, err
}

func exportProject(q querier, pid string) (State, error) {
	s := State{Version: StateVersion, Project: pid, Rows: map[string][]map[string]any{}}
	for _, t := range projectTables {
		rows, err := dumpRows(q, `SELECT * FROM `+t.name+` WHERE `+t.col+`=? ORDER BY `+t.order, pid)
		if missingTable(err) { // OpenSource changes nothing, so an older board hasn't got the newer tables
			rows, err = []map[string]any{}, nil
		}
		if err != nil {
			return s, err
		}
		s.Rows[t.name] = rows
	}
	var err error
	s.Rows["meta"], err = dumpRows(q, `SELECT * FROM meta WHERE key IN (?`+strings.Repeat(",?", len(projectMeta(pid))-1)+`) ORDER BY key`, projectMeta(pid)...)
	if err == nil && len(s.Rows["projects"]) == 0 {
		err = fmt.Errorf("unknown project %q", pid)
	}
	return s, err
}

func missingTable(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "no such table") || strings.Contains(err.Error(), "SQLSTATE 42P01"))
}

// dumpRows reads every column of every row, keyed by column name.
func dumpRows(q querier, query string, args ...any) ([]map[string]any, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		r := make(map[string]any, len(cols))
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				vals[i] = string(b) // the schema has no blobs; keep text readable in JSON
			}
			r[c] = vals[i]
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ImportState replaces each document's project with the document's rows and merges its members into the
// board's (same name: the document wins; other members stay), all in one transaction: if any document
// fails, nothing changes. It refuses while another process holds the board's write lock (object adapter,
// read-only). Comment and event ids are kept unless the board's other projects already use them; then the
// imported ones move past the board's (reply_to links follow), so boards from several machines can merge.
func (d *DB) ImportState(docs []State) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.writable(); err != nil { // under d.mu, like write()
		return err
	}
	tx, err := d.begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if docs, err = renumber(tx, docs); err != nil {
		return err
	}
	if err := importDocs(tx, docs, nil, true); err != nil {
		return err
	}
	if im, ok := d.sync.(importer); ok {
		if err := im.imported(tx); err != nil {
			return err
		}
	}
	if err := d.commit(tx, ""); err != nil {
		return err
	}
	d.nudgeSync()
	return nil
}

// renumber moves the comment and event ids of docs past the ids the board's other projects use, when they
// overlap. Rows are copied, docs is not changed.
func renumber(tx *sql.Tx, docs []State) ([]State, error) {
	var pids []any
	for _, s := range docs {
		if s.Project != "" {
			pids = append(pids, s.Project)
		}
	}
	if len(pids) == 0 {
		return docs, nil
	}
	others := `project NOT IN (?` + strings.Repeat(",?", len(pids)-1) + `)`
	out := slices.Clone(docs)
	for _, table := range []string{"comments", "events"} {
		var top int64
		if err := tx.QueryRow(`SELECT coalesce(max(id),0) FROM `+table+` WHERE `+others, pids...).Scan(&top); err != nil {
			return nil, err
		}
		clash := false
		for _, s := range out {
			for _, r := range s.Rows[table] {
				if id, _ := jsonValue(r["id"]).(int64); id <= top {
					clash = true
				}
			}
		}
		if !clash {
			continue
		}
		for i, s := range out {
			rows := make([]map[string]any, len(s.Rows[table]))
			for j, r := range s.Rows[table] {
				r = maps.Clone(r)
				r["id"] = jsonValue(r["id"]).(int64) + top
				if to, _ := jsonValue(r["reply_to"]).(int64); to != 0 {
					r["reply_to"] = to + top
				}
				rows[j] = r
			}
			s.Rows = maps.Clone(s.Rows)
			s.Rows[table] = rows
			out[i] = s
		}
	}
	return out, nil
}

// checkDoc rejects a document this agent-kanban can't load: a newer format, or rows of another project.
func checkDoc(s State) error {
	if s.Version > StateVersion {
		return fmt.Errorf("state version %d is newer than this agent-kanban understands (%d); upgrade it", s.Version, StateVersion)
	}
	if s.Project == "" {
		for _, r := range s.Rows["meta"] {
			if k, _ := r["key"].(string); k != boardMeta {
				return fmt.Errorf("members state has foreign meta key %q", k)
			}
		}
		return nil
	}
	for _, t := range projectTables {
		for _, r := range s.Rows[t.name] {
			if r[t.col] != s.Project {
				return fmt.Errorf("state for %q has a %s row of project %v", s.Project, t.name, r[t.col])
			}
		}
	}
	for _, r := range s.Rows["meta"] {
		if k, _ := r["key"].(string); !slices.Contains(projectMeta(s.Project), any(k)) {
			return fmt.Errorf("state for %q has foreign meta key %q", s.Project, k)
		}
	}
	return nil
}

// importDocs replaces the rows of every document, and deletes the projects in drop. All deletes run before
// any insert: comment and event ids are global, so a stale project still holding an id the incoming rows
// reuse would otherwise make the insert collide. mergeMembers keeps members the documents don't list
// (an import); without it the members document replaces the table (a pull from the shared state).
func importDocs(tx *sql.Tx, docs []State, drop []string, mergeMembers bool) error {
	for _, s := range docs {
		if err := checkDoc(s); err != nil {
			return err
		}
		if s.Project != "" {
			drop = append(drop, s.Project)
		}
	}
	for _, pid := range drop {
		if err := deleteProject(tx, pid); err != nil {
			return err
		}
	}
	for _, s := range docs {
		if err := importDoc(tx, s, mergeMembers); err != nil {
			return err
		}
	}
	return nil
}

// importDoc inserts one document's rows (checked by checkDoc); its project's old rows are already gone.
func importDoc(tx *sql.Tx, s State, mergeMembers bool) error {
	if s.Project == "" {
		del := `DELETE FROM members`
		var names []any
		if mergeMembers {
			for _, r := range s.Rows["members"] {
				names = append(names, r["name"])
			}
			if len(names) == 0 {
				return nil
			}
			del += ` WHERE name IN (?` + strings.Repeat(",?", len(names)-1) + `)`
		}
		if _, err := tx.Exec(del, names...); err != nil {
			return err
		}
		if err := loadRows(tx, "members", s.Rows["members"]); err != nil {
			return err
		}
		// the high-water mark only ever rises: keep whichever of the board's and the document's is higher
		for _, r := range s.Rows["meta"] {
			var cur int64
			_ = tx.QueryRow(`SELECT CAST(value AS BIGINT) FROM meta WHERE key=?`, boardMeta).Scan(&cur)
			var in int64
			fmt.Sscan(fmt.Sprint(r["value"]), &in)
			if err := putMeta(tx, boardMeta, max(cur, in)); err != nil {
				return err
			}
		}
		return nil
	}
	for _, t := range projectTables {
		if err := loadRows(tx, t.name, s.Rows[t.name]); err != nil {
			return fmt.Errorf("import %s.%s: %w", s.Project, t.name, err)
		}
	}
	if err := loadRows(tx, "meta", s.Rows["meta"]); err != nil {
		return err
	}
	return adoptPlans(tx, s.Project) // a document from before plans had their own table
}

// deleteProject removes every row of project pid (RemoveProject's statements, shared with import).
func deleteProject(tx *sql.Tx, pid string) error {
	for _, t := range projectTables {
		if _, err := tx.Exec(`DELETE FROM `+t.name+` WHERE `+t.col+`=?`, pid); err != nil {
			return err
		}
	}
	_, err := tx.Exec(`DELETE FROM meta WHERE key IN (?`+strings.Repeat(",?", len(projectMeta(pid))-1)+`)`, projectMeta(pid)...)
	return err
}

var warnOnce sync.Once

// loadRows inserts rows into table. Column names come from the document, so only the table's real columns
// are used: a document is data and must never smuggle SQL into the statement.
func loadRows(tx *sql.Tx, table string, rows []map[string]any) error {
	if len(rows) == 0 {
		return nil
	}
	known, err := tableCols(tx, table)
	if err != nil {
		return err
	}
	for _, r := range rows {
		names, marks, args := []string{}, []string{}, []any{}
		for c, v := range r {
			if !known[c] {
				// Written by a newer agent-kanban that added a column: keep the rest, so one machine
				// upgrading first doesn't lock the others out. The value is lost here until this one upgrades.
				warnOnce.Do(func() {
					log.Printf("storage: the board has columns this agent-kanban doesn't know (%s.%s); upgrade it", table, c)
				})
				continue
			}
			names, marks, args = append(names, c), append(marks, "?"), append(args, jsonValue(v))
		}
		if _, err := tx.Exec(`INSERT INTO `+table+` (`+strings.Join(names, ",")+`) VALUES (`+strings.Join(marks, ",")+`)`, args...); err != nil {
			return err
		}
	}
	return nil
}

// tableCols is the set of table's column names in this database.
func tableCols(q querier, table string) (map[string]bool, error) {
	probe, err := q.Query(`SELECT * FROM ` + table + ` LIMIT 0`)
	if err != nil {
		return nil, err
	}
	defer probe.Close()
	cols, err := probe.Columns()
	known := map[string]bool{}
	for _, c := range cols {
		known[c] = true
	}
	return known, err
}

// jsonValue turns a decoded JSON number back into the integer or float the column held.
func jsonValue(v any) any {
	if n, ok := v.(json.Number); ok {
		if i, err := n.Int64(); err == nil {
			return i
		}
		f, _ := n.Float64()
		return f
	}
	return v
}

// MarshalState and UnmarshalState are the canonical encoding: indented JSON, numbers kept exact.
func MarshalState(v any) ([]byte, error) { return json.MarshalIndent(v, "", " ") }

func UnmarshalState(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return errors.Join(errors.New("bad state document"), err)
	}
	return nil
}
