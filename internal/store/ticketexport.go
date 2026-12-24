package store

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// exportTickets brings a project's ticket files in line with its board when storage = files: every
// open ticket has TicketDir/<id>.yml, and generated files of tickets that are done, closed or gone are removed.
// It runs after every write to the project (DB.write) and after a sync pull, rewriting only files whose bytes
// changed, so a re-parented sub-task, a renamed column or a deleted parent all land without per-event cases.
// Failures are logged, never returned: the board write already succeeded.
// ponytail: renders every ticket on each write; fine for hundreds of tickets, track dirty ids if boards get huge.
func (d *DB) exportTickets(pid string) {
	if err := d.syncTicketFiles(pid); err != nil {
		log.Printf("ticket files (%s): %v", pid, err)
	}
}

// renderStories is the file content of every story of the project, by file name.
func renderStories(q querier, pid string) (map[string][]byte, error) {
	cm, err := commentsByItem(q, pid)
	if err != nil {
		return nil, err
	}
	stories, err := getStories(q, pid, cm)
	if err != nil || len(stories) == 0 {
		return map[string][]byte{}, err
	}
	cols, err := getColumns(q, pid)
	if err != nil {
		return nil, err
	}
	tasks, err := getTasks(q, pid, nil)
	if err != nil {
		return nil, err
	}
	tasksByStory, tcols, done := ByStory(tasks), ticketCols(cols), Finished(cols)
	want := map[string][]byte{}
	for _, st := range stories {
		b, err := renderYAML(storyFileOf(st, tasksByStory[st.ID], tcols, done))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", st.ID, err)
		}
		want[st.ID+".yml"] = b
	}
	return want, nil
}

// renderTickets is the file content of every open ticket of the project, by file name.
func renderTickets(q querier, pid string) (map[string][]byte, error) {
	cols, err := getColumns(q, pid)
	if err != nil {
		return nil, err
	}
	cm, err := commentsByItem(q, pid)
	if err != nil {
		return nil, err
	}
	tasks, err := getTasks(q, pid, cm)
	if err != nil {
		return nil, err
	}
	finished, tcols := Finished(cols), ticketCols(cols)
	subs := map[string][]Task{}
	for _, t := range tasks {
		if t.Parent != "" {
			subs[t.Parent] = append(subs[t.Parent], t)
		}
	}
	want := map[string][]byte{}
	for _, t := range tasks {
		if finished[t.Column] {
			continue
		}
		b, err := renderYAML(ticketFileOf(t, tcols, subs[t.ID]))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", t.ID, err)
		}
		want[t.ID+".yml"] = b
	}
	return want, nil
}

func (d *DB) syncTicketFiles(pid string) error {
	dir, _ := d.projectDir(d.db, pid)
	if dir == "" {
		return nil // no folder on disk: nothing to export, as with plan files
	}
	st, err := getSettings(d.db, pid)
	if err != nil {
		return nil
	}
	// empty when the setting is off: generated files left over from when it was on are removed
	tickets, stories := map[string][]byte{}, map[string][]byte{}
	if st.Storage == StorageFiles {
		if tickets, err = renderTickets(d.db, pid); err != nil {
			return err
		}
		if stories, err = renderStories(d.db, pid); err != nil {
			return err
		}
	}
	return errors.Join(syncDir(dir, TicketDir, tickets), syncDir(dir, StoryDir, stories))
}

// syncDir makes the generated .yml files in the project's folder sub (TicketDir, StoryDir) exactly want: files
// are written when their bytes changed, and generated files not in want are removed. Other files are left alone.
func syncDir(dir, sub string, want map[string][]byte) error {
	tdir, _, err := planFile(dir, sub) // resolved inside the project folder, symlinks included
	if err != nil {
		return err
	}
	if len(want) > 0 {
		if err := os.MkdirAll(tdir, 0o755); err != nil {
			return err
		}
	}
	var errs []error
	for name, b := range want {
		if filepath.Base(name) != name { // ids come from imports and synced boards: never write outside this folder
			errs = append(errs, fmt.Errorf("%q is not a file name; not written", name))
			continue
		}
		errs = append(errs, writeFileAtomic(filepath.Join(tdir, name), b))
	}
	entries, err := os.ReadDir(tdir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if _, keep := want[name]; keep || !e.Type().IsRegular() || !strings.HasSuffix(name, ".yml") {
			continue
		}
		p := filepath.Join(tdir, name)
		if generatedTicket(p) {
			errs = append(errs, os.Remove(p))
		}
	}
	return errors.Join(errs...)
}

// generatedTicket reports whether the file starts with the export's header: other files are never removed.
func generatedTicket(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, len(ticketHeader))
	n, _ := f.Read(head)
	return string(head[:n]) == ticketHeader
}

// writeFileAtomic writes b to path through a fresh temp file and a rename (an editor never sees half a file,
// and no fixed temp name a symlink could sit on), unless the file already holds b. A symlink at path is refused.
func writeFileAtomic(path string, b []byte) error {
	if fi, err := os.Lstat(path); err == nil {
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", path)
		}
		if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, b) {
			return nil
		}
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".kanban-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // a no-op once renamed
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	os.Chmod(tmp, 0o644)
	return os.Rename(tmp, path)
}
