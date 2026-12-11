// Project folders per machine. A project's folder (projects.dir) is an absolute path saved in the board state,
// so on a shared backend (Postgres, S3, a team folder) it is the first machine's path. Two fixes live here:
//   - identity: AddProject also matches a project by its normalised git remote (projects.origin), so each
//     teammate's checkout of one repo lands on the same project instead of creating "app-2";
//   - files: plan and ticket files (planfile.go, ticketexport.go) go to this machine's folder for the project,
//     remembered when it registers, else the stored dir if it exists here, else nowhere.
package store

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"time"
)

// gitOrigin is dir's "origin" remote, normalised (see normOrigin); "" when dir is no git repo or git is missing.
func gitOrigin(dir string) string {
	if dir == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return ""
	}
	return normOrigin(string(out))
}

// normOrigin turns every spelling of one remote into host/path, without credentials:
// git@github.com:o/r.git, https://user:token@github.com/o/r and ssh://git@github.com/o/r/ → github.com/o/r.
func normOrigin(u string) string {
	u = strings.TrimSpace(u)
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	} else if i := strings.Index(u, ":"); i > 0 && !strings.Contains(u[:i], "/") {
		u = u[:i] + "/" + u[i+1:] // scp-like host:path
	}
	if at, slash := strings.Index(u, "@"), strings.Index(u+"/", "/"); at >= 0 && at < slash {
		u = u[at+1:] // user[:token]@ never reaches the shared state
	}
	if slash := strings.Index(u+"/", "/"); strings.Contains(u[:slash], ":") {
		u = u[:strings.LastIndex(u[:slash], ":")] + u[slash:] // drop a port: ssh://host:2222/o/r and https://host/o/r are one repo
	}
	return strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(u, "/"), ".git"))
}

// findProject is the project registered from dir, else one of the same repo (origin) whose checkout is
// not on this machine: a teammate's, on a shared backend. Another checkout here (a worktree, a second
// clone) keeps its own project, so its files and `watch` stay in its folder. had is the project's stored origin.
func (d *DB) findProject(q querier, dir, origin string) (p Project, had string, ok bool) {
	if dir == "" {
		return p, "", false
	}
	if q.QueryRow(`SELECT id,name,dir,created,origin FROM projects WHERE dir=?`, dir).Scan(&p.ID, &p.Name, &p.Dir, &p.Created, &had) == nil {
		return p, had, true
	}
	if origin == "" {
		return p, "", false
	}
	rows, err := q.Query(`SELECT id,name,dir,created FROM projects WHERE origin=? ORDER BY created`, origin)
	if err != nil {
		return p, "", false
	}
	defer rows.Close()
	for rows.Next() {
		if rows.Scan(&p.ID, &p.Name, &p.Dir, &p.Created) != nil {
			return Project{}, "", false
		}
		d.stMu.Lock()
		_, claimed := d.localDir[p.ID]
		d.stMu.Unlock()
		if !claimed && !isDir(p.Dir) {
			return p, origin, true
		}
	}
	return Project{}, "", false
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return p != "" && err == nil && fi.IsDir()
}

// setDir records dir as this machine's folder for pid, replacing any earlier one.
func (d *DB) setDir(pid, dir string) {
	d.stMu.Lock()
	defer d.stMu.Unlock()
	if isDir(dir) {
		d.localDir[pid] = dir
	} else {
		delete(d.localDir, pid)
	}
}

// forgetDir drops pid's folder: the project is gone (removed here, or deleted in the shared state).
func (d *DB) forgetDir(pid string) {
	d.stMu.Lock()
	delete(d.localDir, pid)
	d.stMu.Unlock()
}

// rememberDir records dir as this machine's folder for pid (the first one registered wins).
// ponytail: in memory, rebuilt each start as the server registers its folder; projects added from other
// folders fall back to the stored dir after a restart. Persist it locally if that ever matters.
func (d *DB) rememberDir(pid, dir string) {
	if !isDir(dir) {
		return // not a folder on this machine
	}
	d.stMu.Lock()
	defer d.stMu.Unlock()
	if _, ok := d.localDir[pid]; !ok {
		d.localDir[pid] = dir
	}
}

// projectDir is the project's folder on this machine, "" when it has none here.
func (d *DB) projectDir(q querier, pid string) (string, error) {
	d.stMu.Lock()
	dir, ok := d.localDir[pid]
	d.stMu.Unlock()
	if ok {
		return dir, nil
	}
	if err := q.QueryRow(`SELECT dir FROM projects WHERE id=?`, pid).Scan(&dir); err != nil {
		return "", err
	}
	if !isDir(dir) {
		return "", nil // another machine's path: never write files there
	}
	return dir, nil
}
