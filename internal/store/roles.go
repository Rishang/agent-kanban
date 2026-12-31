package store

import (
	"slices"
	"strings"
)

// ColRole is a column's place in the workflow: its explicit role (done, closed), else a guess from its id/name and position.
// web/index.html (doingCols) guesses the in-progress columns the same way: change both.
func ColRole(cols []Column, i int) string {
	if cols[i].Role != "" {
		return cols[i].Role
	}
	if d, ok := DoneColumn(cols); ok && d.ID == cols[i].ID {
		return RoleDone
	}
	start, _ := StartColumn(cols)
	n := strings.ToLower(cols[i].ID + " " + cols[i].Name)
	switch {
	case strings.Contains(n, "review") || strings.Contains(n, "qa") || strings.Contains(n, "test"):
		return "review"
	case strings.Contains(n, "progress") || strings.Contains(n, "doing") || strings.Contains(n, "wip") || strings.Contains(n, "active"):
		return "in_progress"
	case cols[i].ID == start.ID: // the first open column, even when Closed sits before it
		return "todo"
	}
	return ""
}

// ColByRole returns the first column with role, falling back to the open column after todo for in_progress.
func ColByRole(cols []Column, role string) (Column, bool) {
	for i := range cols {
		if ColRole(cols, i) == role {
			return cols[i], true
		}
	}
	if role == "in_progress" {
		fin := Finished(cols)
		if i := slices.IndexFunc(cols, func(c Column) bool { return !fin[c.ID] }); i >= 0 && i+1 < len(cols) && !fin[cols[i+1].ID] {
			return cols[i+1], true
		}
	}
	return Column{}, false
}

// NewTaskColumn is the column a task gets when none is given: the board's default, or the first open one if that is gone.
func NewTaskColumn(cols []Column, st Settings) string {
	if slices.ContainsFunc(cols, func(c Column) bool { return c.ID == st.DefaultCol }) {
		return st.DefaultCol
	}
	if c, ok := StartColumn(cols); ok {
		return c.ID
	}
	return cols[0].ID
}
