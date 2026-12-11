package store

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestNormOrigin(t *testing.T) {
	for _, u := range []string{"git@github.com:Org/Repo.git", "https://user:tok@github.com/org/repo", "ssh://git@github.com/org/repo/",
		"https://github.com/org/repo.git\n", "ssh://git@github.com:2222/org/repo.git"} {
		if got := normOrigin(u); got != "github.com/org/repo" {
			t.Errorf("%q → %q", u, got)
		}
	}
}

// Two machines, one shared board (a file:// bucket): each checkout of the same repo finds the one project,
// and plan files go to the checkout of the machine that writes them.
func TestProjectAcrossMachines(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	checkout := func() string {
		dir := t.TempDir()
		for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "git@github.com:org/app.git"}} {
			if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
		}
		return dir
	}
	sc := &SyncConfig{URL: "file://" + t.TempDir()}
	alice, bob := checkout(), checkout()

	a := openTest(t, filepath.Join(t.TempDir(), "a.db"), sc)
	pa, err := a.AddProject("app", alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil { // frees the lock for bob's machine
		t.Fatal(err)
	}
	// Bob's machine has no checkout at alice's path. (On one machine, a second checkout of a repo whose
	// first checkout is still here is a worktree: it keeps its own project.)
	os.RemoveAll(alice)

	b := openTest(t, filepath.Join(t.TempDir(), "b.db"), sc)
	pb, err := b.AddProject("app", bob)
	if err != nil || pb.ID != pa.ID {
		t.Fatalf("bob got %q (%v), want alice's %q", pb.ID, err, pa.ID)
	}
	s, _ := b.Project(pb.ID)
	task, _ := s.CreateTask("bob", "ui", TaskInput{Title: "Shared"})
	inStory(t, s, task.ID)
	body := "# Plan"
	if _, err := s.SetPlan("bob", "mcp", PlanInput{ID: task.ID, Body: &body}); err != nil {
		t.Fatal(err)
	}
	task, _ = s.Task(task.ID)
	if _, err := os.Stat(filepath.Join(bob, task.PlanPath)); err != nil {
		t.Fatalf("plan file not in bob's checkout: %v", err)
	}
	if ps, _ := b.Projects(); len(ps) != 1 || ps[0].Dir != bob {
		t.Fatalf("projects on bob's machine: %+v", ps)
	}
}

// A worktree (second checkout of the same repo on this machine) keeps its own project and its own files.
func TestWorktreeKeepsOwnProject(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	main, wt := t.TempDir(), t.TempDir()
	for _, dir := range []string{main, wt} {
		for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/org/app"}} {
			if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
		}
	}
	d := openTest(t, filepath.Join(t.TempDir(), "k.db"), nil)
	a, _ := d.AddProject("app", main)
	b, err := d.AddProject("app", wt)
	if err != nil || a.ID == b.ID {
		t.Fatalf("worktree joined %q (%v), want its own project", b.ID, err)
	}
}

// A project made before Project files became the default moves to it once, and gets its git remote.
func TestUpgradeProjects(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	repo, path := t.TempDir(), filepath.Join(t.TempDir(), "k.db")
	exec.Command("git", "-C", repo, "init", "-q").Run()
	exec.Command("git", "-C", repo, "remote", "add", "origin", "git@github.com:org/old.git").Run()
	d, err := Open(path, "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := d.AddProject("old", repo)
	s, _ := d.Project(p.ID)
	s.CreateTask("me", "ui", TaskInput{Title: "open ticket"})
	// as an older version left it: database only, no origin, upgrade not run
	st, _ := getSettings(d.db, p.ID)
	st.Storage = ""
	putMeta(d.db, "settings:"+p.ID, st)
	d.db.Exec(`UPDATE projects SET origin=''`)
	d.db.Exec(`DELETE FROM meta WHERE key='migrated:files-default'`)
	os.RemoveAll(filepath.Join(repo, ".agent-kanban"))
	d.Close()

	d = openTest(t, path, nil)
	if st, _ := getSettings(d.db, p.ID); st.Storage != StorageFiles {
		t.Fatalf("storage %q, want files", st.Storage)
	}
	var origin string
	d.db.QueryRow(`SELECT origin FROM projects WHERE id=?`, p.ID).Scan(&origin)
	if origin != "github.com/org/old" {
		t.Fatalf("origin %q", origin)
	}
	if _, err := os.Stat(filepath.Join(repo, TicketDir, "KB-1.yml")); err != nil {
		t.Fatalf("ticket file not written on upgrade: %v", err)
	}
}
