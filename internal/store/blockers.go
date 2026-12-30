package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Links between tasks. A task waits for the tasks in its BlockedBy, and a sub-task for its parent's too: starting it
// is starting the parent's work. "Blocked" is never stored, it follows from the columns those tasks are in.

// OpenBlockers maps each task to the unfinished tasks it waits for, its parent's included. A blocker that no longer
// exists counts as finished. A parent's open sub-tasks are not in here.
func OpenBlockers(cols []Column, tasks []Task) map[string][]Task {
	fin, byID, out := Finished(cols), map[string]Task{}, map[string][]Task{}
	for _, t := range tasks {
		byID[t.ID] = t
	}
	for _, t := range tasks {
		for _, id := range cleanIDs(slices.Concat(t.BlockedBy, byID[t.Parent].BlockedBy)) {
			if b, ok := byID[id]; ok && !fin[b.Column] {
				out[t.ID] = append(out[t.ID], b)
			}
		}
	}
	return out
}

// cleanIDs is ids trimmed, without blanks and repeats, in the same order. Never nil: it is stored as JSON.
func cleanIDs(ids []string) []string {
	out := []string{}
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// taskLinks loads only what makes tasks wait for each other: each task's id, parent and blockers.
func taskLinks(q querier, pid string) ([]Task, error) {
	rows, err := q.Query(`SELECT id,parent,blocked_by FROM tasks WHERE project=? ORDER BY pos`, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		var t Task
		var blockers string
		if err := rows.Scan(&t.ID, &t.Parent, &blockers); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(blockers), &t.BlockedBy)
		out = append(out, t)
	}
	return out, rows.Err()
}

// setBlockers replaces t.BlockedBy with ids, once they are checked: every one is another task of the project, and none
// makes a loop. t has its new parent already; moved says that it changed, which can make a loop too.
func (s *Store) setBlockers(q querier, t *Task, ids []string, moved bool) error {
	ts, err := taskLinks(q, s.pid)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, o := range ts {
		known[o.ID] = true
	}
	next, added := []string{}, false
	for _, id := range cleanIDs(ids) {
		had := slices.Contains(t.BlockedBy, id)
		switch {
		case id == t.ID:
			return errors.New("a task can't wait for itself")
		case !known[id] && had: // deleted by an older agent-kanban on a shared board, which leaves the link
			continue
		case !known[id]:
			return fmt.Errorf("blocked_by: task %q not found", id)
		}
		next, added = append(next, id), added || !had
	}
	t.BlockedBy, moved = next, moved && t.Parent != ""
	if !added && !moved {
		return nil // only removing links can't make a loop, and may be what undoes one
	}
	ts = append([]Task{*t}, slices.DeleteFunc(ts, func(o Task) bool { return o.ID == t.ID })...) // t first: the clearest message
	waits := waitsFor(ts)
	for _, o := range ts {
		if o.ID != t.ID && o.Parent != t.ID { // t's links are its sub-tasks' too
			continue
		}
		path := loopThrough(waits, o.ID)
		if path == nil {
			continue
		}
		if moved && (!added || !slices.Contains(t.BlockedBy, path[1])) && path[0] != path[1] {
			return fmt.Errorf("%s can't be a sub-task of %s: that is a loop (%s)", t.ID, t.Parent, strings.Join(path, " → "))
		}
		return loopError(*t, path)
	}
	return nil
}

// loopError refuses the links of t that make path, a loop from t or one of its sub-tasks.
func loopError(t Task, path []string) error {
	from, to := path[0], path[1]
	if from == to { // a parent waiting for its own sub-task, which so waits for itself
		parent := t.ID
		if from == t.ID {
			parent = t.Parent
		}
		return fmt.Errorf("%s can't wait for its own sub-task %s: that is a loop (a sub-task waits for what its parent waits for)", parent, to)
	}
	if slices.Contains(t.BlockedBy, to) {
		from = t.ID
	}
	return fmt.Errorf("%s can't wait for %s: that is a loop (%s)", from, to, strings.Join(path, " → "))
}

// waitsFor maps each task to all it waits for before it can be finished: its parent's blockers, its own, and its
// sub-tasks. Columns don't count: a finished task can be reopened.
func waitsFor(ts []Task) map[string][]string {
	blockers, waits := map[string][]string{}, map[string][]string{}
	for _, t := range ts {
		blockers[t.ID] = t.BlockedBy
	}
	for _, t := range ts {
		waits[t.ID] = slices.Concat(blockers[t.Parent], t.BlockedBy)
	}
	for _, t := range ts {
		if t.Parent != "" {
			waits[t.Parent] = append(waits[t.Parent], t.ID)
		}
	}
	return waits
}

// loopThrough is the shortest loop from task id back to itself (KB-1, KB-2, KB-1), or nil. Loops that don't go through
// id are walked once and ignored.
func loopThrough(waits map[string][]string, id string) []string {
	from := map[string]string{} // visited task → the one it was reached from
	for queue := []string{id}; len(queue) > 0; queue = queue[1:] {
		for _, next := range waits[queue[0]] {
			if _, seen := from[next]; seen {
				continue
			}
			from[next] = queue[0]
			if next != id {
				queue = append(queue, next)
				continue
			}
			path := []string{id}
			for at := from[id]; at != id; at = from[at] {
				path = append(path, at)
			}
			path = append(path, id)
			slices.Reverse(path)
			return path
		}
	}
	return nil
}

// dropGoneBlockers takes tasks that no longer exist off the other tasks' blocked_by.
func dropGoneBlockers(tx *sql.Tx, pid string) error {
	ts, err := taskLinks(tx, pid)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, t := range ts {
		known[t.ID] = true
	}
	for _, t := range ts {
		left := slices.DeleteFunc(slices.Clone(t.BlockedBy), func(id string) bool { return !known[id] })
		if len(left) == len(t.BlockedBy) {
			continue
		}
		if _, err := tx.Exec(`UPDATE tasks SET blocked_by=? WHERE project=? AND id=?`, jsonStr(left), pid, t.ID); err != nil {
			return err
		}
	}
	return nil
}

// checkImportBlockers applies the same rules to an import file: blockers exist in it, aren't the task itself and make no loop.
func checkImportBlockers(ts []Task) error {
	known := map[string]bool{}
	for _, t := range ts {
		known[t.ID] = true
	}
	for i := range ts {
		t := &ts[i]
		t.BlockedBy = cleanIDs(t.BlockedBy)
		for _, id := range t.BlockedBy {
			if id == t.ID {
				return fmt.Errorf("task %s: a task can't wait for itself", t.ID)
			}
			if !known[id] {
				return fmt.Errorf("task %s: blocked_by %s is not in the import", t.ID, id)
			}
		}
	}
	waits := waitsFor(ts)
	for _, t := range ts {
		if path := loopThrough(waits, t.ID); path != nil {
			return loopError(t, path)
		}
	}
	return nil
}
