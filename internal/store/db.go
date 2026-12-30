package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math/rand/v2"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	turso "turso.tech/database/tursogo"
)

// DB is the one database file holding every project. Use Project(id) for a board.
type DB struct {
	db   *sql.DB
	path string
	me   string
	mu   sync.Mutex // serialises writes (and sync) so validation + write are atomic

	sync     Adapter // nil for a plain local file; else Turso, Postgres or the object adapter (adapter.go)
	syncCfg  *SyncConfig
	syncSt   SyncStatus
	pushSoon chan struct{}

	// Notify receives every committed event; project "" means the project list changed.
	Notify func(project string, e Event)

	stMu     sync.Mutex // guards seen and syncSt
	seen     map[string]int64
	planMod  map[string]string // project|plan|linked file → mtime+size RefreshPlans last read (guarded by stMu)
	localDir map[string]string // project → its folder on this machine (guarded by stMu; projectdir.go)
	readOnly bool              // opened by OpenSource: every write is refused

	mirrorMu     sync.Mutex                   // serialises mirror runs; guards mirrored and mirrorFailed
	mirrored     map[string]map[string]string // project/table → task → row (JSON) last sent to the mirror
	mirrorFailed map[string]time.Time         // project/table → when its last send failed (retried after mirrorRetry)
}

type Project struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Dir     string `json:"dir,omitempty"` // folder it was registered from (may differ per machine)
	Created int64  `json:"created"`
}

// SyncConfig turns on optional Turso Cloud sync.
type SyncConfig struct {
	URL      string // libsql://… or https://…
	Token    string
	Interval time.Duration
}

type SyncStatus struct {
	Remote   string `json:"remote"`
	LastPull int64  `json:"lastPull,omitempty"`
	LastPush int64  `json:"lastPush,omitempty"`
	Error    string `json:"error,omitempty"`
	ReadOnly string `json:"readOnly,omitempty"` // why writes are refused (object storage lock held elsewhere)
}

var schema = []string{
	`CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS projects (id TEXT PRIMARY KEY, name TEXT NOT NULL, dir TEXT NOT NULL DEFAULT '', created INTEGER NOT NULL,
		origin TEXT NOT NULL DEFAULT '')`,
	`CREATE TABLE IF NOT EXISTS columns (project TEXT NOT NULL, id TEXT NOT NULL, name TEXT NOT NULL, color TEXT NOT NULL,
		wip INTEGER NOT NULL DEFAULT 0, pos INTEGER NOT NULL, role TEXT NOT NULL DEFAULT '', PRIMARY KEY (project, id))`,
	`CREATE TABLE IF NOT EXISTS members (name TEXT PRIMARY KEY, color TEXT NOT NULL, agent INTEGER NOT NULL DEFAULT 0,
		pos INTEGER NOT NULL DEFAULT 0, icon TEXT NOT NULL DEFAULT '')`,
	`CREATE TABLE IF NOT EXISTS labels (project TEXT NOT NULL, name TEXT NOT NULL, color TEXT NOT NULL, pos INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (project, name))`,
	`CREATE TABLE IF NOT EXISTS tasks (project TEXT NOT NULL, id TEXT NOT NULL, title TEXT NOT NULL, descr TEXT NOT NULL DEFAULT '',
		col TEXT NOT NULL, priority TEXT NOT NULL, assignee TEXT NOT NULL DEFAULT '', due TEXT NOT NULL DEFAULT '',
		labels TEXT NOT NULL DEFAULT '[]', checklist TEXT NOT NULL DEFAULT '[]', pos REAL NOT NULL, created INTEGER NOT NULL,
		updated INTEGER NOT NULL, link TEXT NOT NULL DEFAULT '', human INTEGER NOT NULL DEFAULT 0, parent TEXT NOT NULL DEFAULT '',
		plan TEXT NOT NULL DEFAULT '', plan_status TEXT NOT NULL DEFAULT '', plan_version INTEGER NOT NULL DEFAULT 0, plan_path TEXT NOT NULL DEFAULT '', plan_approved INTEGER NOT NULL DEFAULT 0, plan_updated INTEGER NOT NULL DEFAULT 0,
		story TEXT NOT NULL DEFAULT '', plan_id TEXT NOT NULL DEFAULT '', step_of TEXT NOT NULL DEFAULT '', blocked_by TEXT NOT NULL DEFAULT '[]', PRIMARY KEY (project, id))`,
	// A plan of one or more tasks (tasks.plan_id). The tasks' own plan columns are from when a plan was part of its
	// task: adoptPlans moves them here; only plan_version is still used, on a task whose plan was removed.
	`CREATE TABLE IF NOT EXISTS plans (project TEXT NOT NULL, id TEXT NOT NULL, body TEXT NOT NULL, status TEXT NOT NULL,
		version INTEGER NOT NULL, path TEXT NOT NULL DEFAULT '', approved INTEGER NOT NULL DEFAULT 0, updated INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (project, id))`,
	`CREATE TABLE IF NOT EXISTS stories (project TEXT NOT NULL, id TEXT NOT NULL, title TEXT NOT NULL, descr TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'open', labels TEXT NOT NULL DEFAULT '[]', created INTEGER NOT NULL, updated INTEGER NOT NULL,
		PRIMARY KEY (project, id))`,
	`CREATE TABLE IF NOT EXISTS comments (id INTEGER PRIMARY KEY, project TEXT NOT NULL, task_id TEXT NOT NULL, who TEXT NOT NULL,
		text TEXT NOT NULL, t INTEGER NOT NULL, quote TEXT NOT NULL DEFAULT '', prefix TEXT NOT NULL DEFAULT '', suffix TEXT NOT NULL DEFAULT '',
		section TEXT NOT NULL DEFAULT '', plan_version INTEGER NOT NULL DEFAULT 0, reply_to INTEGER NOT NULL DEFAULT 0, resolved INTEGER NOT NULL DEFAULT 0)`,
	`CREATE INDEX IF NOT EXISTS comments_task ON comments(project, task_id)`,
	`CREATE TABLE IF NOT EXISTS events (id INTEGER PRIMARY KEY, project TEXT NOT NULL, t INTEGER NOT NULL, who TEXT NOT NULL,
		via TEXT NOT NULL, action TEXT NOT NULL, task_id TEXT NOT NULL DEFAULT '', detail TEXT NOT NULL DEFAULT '')`,
	`CREATE INDEX IF NOT EXISTS events_project ON events(project, id)`,
}

// Open opens (or creates) the database. sc is nil for a purely local file.
func Open(path, me string, sc *SyncConfig) (*DB, error) { return open(path, me, sc, false) }

// OpenSource opens a board only to read it (`state export`, the source of `state migrate`): it changes
// nothing, not the schema, not the members, and it never takes an object storage lock.
func OpenSource(path, me string, sc *SyncConfig) (*DB, error) { return open(path, me, sc, true) }

func open(path, me string, sc *SyncConfig, readOnly bool) (*DB, error) {
	d := &DB{path: path, me: me, readOnly: readOnly, seen: map[string]int64{}, planMod: map[string]string{}, localDir: map[string]string{}}
	var err error
	if sc == nil {
		d.db, err = sql.Open("turso", path)
	} else {
		d.syncCfg, d.pushSoon = sc, make(chan struct{}, 1)
		d.syncSt.Remote = redactURL(sc.URL)
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		d.sync, err = newAdapter(sc, path)
		if err == nil {
			d.db, err = d.sync.Connect(ctx)
		}
		if err != nil {
			err = fmt.Errorf("storage %s: %w", d.syncSt.Remote, err)
		}
	}
	if err != nil {
		return nil, err
	}
	_, inMemory := d.sync.(*objectAdapter)
	if readOnly && inMemory {
		err = d.createSchema() // an empty in-memory engine: the tables must exist before the bucket loads into them
	} else if !readOnly {
		err = d.setup()
	}
	if err != nil {
		d.db.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if _, ok := d.sync.(remote); ok {
		d.path = d.syncSt.Remote // what the board reports as its database (Board.db): there is no local file
	}
	if a, ok := d.sync.(attacher); ok {
		if err := a.attach(d); err != nil {
			d.db.Close()
			return nil, fmt.Errorf("storage %s: %w", d.syncSt.Remote, err)
		}
	}
	d.warnMixedStorage()
	return d, nil
}

// setup creates the schema, upgrades it and adds the local user. Every step is idempotent, and on Postgres
// every ADD COLUMN is IF NOT EXISTS, so servers starting together don't trip over each other; the one
// race left (two first-ever starts creating the same table) fails one of them, and a second try finds the table.
func (d *DB) setup() error {
	var err error
	for try := 0; try < 2; try++ {
		if try > 0 {
			time.Sleep(time.Duration(100+rand.IntN(400)) * time.Millisecond)
		}
		if err = d.createSchema(); err == nil {
			break
		}
	}
	if err != nil {
		return err
	}
	if err := d.migrate(); err != nil {
		return fmt.Errorf("upgrade: %w", err)
	}
	return d.ensureMembers(d.me)
}

func (d *DB) createSchema() error {
	for _, q := range schema {
		if _, err := d.db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// warnMixedStorage logs projects whose old settings mirrored plans to Supabase but kept tickets as files:
// they now use Project files for both, so plans stop mirroring and get .mdx files in the repo.
func (d *DB) warnMixedStorage() {
	ps, _ := d.Projects()
	for _, p := range ps {
		if st, err := getSettings(d.db, p.ID); err == nil && st.oldMixed {
			log.Printf("project %s: plans were mirrored to Supabase and tickets kept as files; both now use Project files and plans stop mirroring. Pick Supabase in Settings to keep the mirror", p.Name)
		}
	}
}

// migrate upgrades databases created by older versions. Each step is idempotent.
func (d *DB) migrate() error {
	add := func(col, ddl string) string { return `ALTER TABLE tasks ADD COLUMN ` + col + ` ` + ddl }
	cadd := func(col, ddl string) string { return `ALTER TABLE comments ADD COLUMN ` + col + ` ` + ddl }
	steps := []struct {
		probe  string
		alters []string
	}{
		// a project's git remote, so every machine's checkout of one repo finds the same project (projectdir.go).
		{`SELECT origin FROM projects LIMIT 0`, []string{`ALTER TABLE projects ADD COLUMN origin TEXT NOT NULL DEFAULT ''`}},
		{`SELECT role FROM columns LIMIT 0`, []string{`ALTER TABLE columns ADD COLUMN role TEXT NOT NULL DEFAULT ''`}},
		// sub-tasks: the default keeps every existing task top-level; older binaries ignore the column.
		{`SELECT parent FROM tasks LIMIT 0`, []string{add("parent", `TEXT NOT NULL DEFAULT ''`)}},
		// implementation plans (markdown) reviewed on the board.
		{`SELECT plan FROM tasks LIMIT 0`, []string{add("plan", `TEXT NOT NULL DEFAULT ''`),
			add("plan_status", `TEXT NOT NULL DEFAULT ''`), add("plan_version", `INTEGER NOT NULL DEFAULT 0`)}},
		// plans kept as files in the repo (storage = files).
		{`SELECT plan_path FROM tasks LIMIT 0`, []string{add("plan_path", `TEXT NOT NULL DEFAULT ''`)}},
		// the plan version a human last approved (0 = never).
		{`SELECT plan_approved FROM tasks LIMIT 0`, []string{add("plan_approved", `INTEGER NOT NULL DEFAULT 0`)}},
		// when the plan last changed (the task's own `updated` also moves on comments and column moves); existing plans start from it.
		{`SELECT plan_updated FROM tasks LIMIT 0`, []string{add("plan_updated", `INTEGER NOT NULL DEFAULT 0`), `UPDATE tasks SET plan_updated=updated WHERE plan<>''`}},
		// the story a task is in (optional).
		{`SELECT story FROM tasks LIMIT 0`, []string{add("story", `TEXT NOT NULL DEFAULT ''`)}},
		// the plan a task is on; adoptAllPlans fills it for plans kept on their task.
		{`SELECT plan_id FROM tasks LIMIT 0`, []string{add("plan_id", `TEXT NOT NULL DEFAULT ''`)}},
		// the plan a sub-task was added for (Task.StepOf); adoptPlans marks those of plans kept on their task.
		{`SELECT step_of FROM tasks LIMIT 0`, []string{add("step_of", `TEXT NOT NULL DEFAULT ''`), markSteps}},
		// the tasks a task waits for (JSON list of ids); the default leaves existing tasks without links.
		{`SELECT blocked_by FROM tasks LIMIT 0`, []string{add("blocked_by", `TEXT NOT NULL DEFAULT '[]'`)}},
		// comments on a passage of a plan (quote anchor), replies and resolving; defaults leave old comments plain.
		{`SELECT quote FROM comments LIMIT 0`, []string{cadd("quote", `TEXT NOT NULL DEFAULT ''`), cadd("prefix", `TEXT NOT NULL DEFAULT ''`),
			cadd("suffix", `TEXT NOT NULL DEFAULT ''`), cadd("section", `TEXT NOT NULL DEFAULT ''`), cadd("plan_version", `INTEGER NOT NULL DEFAULT 0`),
			cadd("reply_to", `INTEGER NOT NULL DEFAULT 0`), cadd("resolved", `INTEGER NOT NULL DEFAULT 0`)}},
	}
	for _, st := range steps {
		if rows, err := d.db.Query(st.probe); err == nil {
			rows.Close()
			continue
		}
		for _, q := range st.alters {
			if _, err := d.db.Exec(q); err != nil {
				return err
			}
		}
	}
	if err := d.addColumnRoles(); err != nil {
		return err
	}
	if err := d.adoptAllPlans(); err != nil {
		return err
	}
	return d.upgradeProjects()
}

// upgradeProjects runs once per database and brings projects made before this version in line with it:
//   - Project files became the default for a project with a folder, so every such project still on the
//     old default (board database only) moves to it and gets its plan and ticket files now. The setting
//     can't tell "never chose" from "chose the database": both move.
//   - a project whose folder is on this machine gets its git remote (origin), so teammates' checkouts of
//     the repo find it on a shared backend (see projectdir.go).
func (d *DB) upgradeProjects() error {
	const key = "migrated:files-default"
	var n int
	if err := d.db.QueryRow(`SELECT count(*) FROM meta WHERE key=?`, key).Scan(&n); err != nil || n > 0 {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	tx, err := d.begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ps, err := dumpRows(tx, `SELECT id, dir, origin FROM projects WHERE dir<>'' ORDER BY id`)
	if err != nil {
		return err
	}
	var moved []string
	for _, r := range ps {
		pid, dir := r["id"].(string), r["dir"].(string)
		if o := gitOrigin(dir); o != "" && r["origin"] == "" {
			if _, err := tx.Exec(`UPDATE projects SET origin=? WHERE id=?`, o, pid); err != nil {
				return err
			}
		}
		st, err := getSettings(tx, pid)
		if err != nil || st.Storage != "" {
			continue
		}
		st.Storage = StorageFiles
		if err := putMeta(tx, "settings:"+pid, st); err != nil {
			return err
		}
		moved = append(moved, pid)
	}
	if err := putMeta(tx, key, 1); err != nil {
		return err
	}
	if err := d.commit(tx, ""); err != nil {
		return err
	}
	for _, pid := range moved {
		log.Printf("project %s: plans and tickets now also live in its repo (.agent-kanban/); Settings → Data → Storage switches back", pid)
		d.reconcile(pid)
	}
	d.nudgeSync()
	return nil
}

// addColumnRoles runs once per database: on every board without roles, the last column becomes the done
// column (what it already meant) and a "Not planned" column (role closed) is put first, before Todo, for tasks that won't be done.
func (d *DB) addColumnRoles() error {
	const key = "migrated:column-roles"
	var n int
	if err := d.db.QueryRow(`SELECT count(*) FROM meta WHERE key=?`, key).Scan(&n); err != nil || n > 0 {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	tx, err := d.begin() // on Postgres, queued behind other servers' writes
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ps, err := tx.Query(`SELECT id FROM projects`)
	if err != nil {
		return err
	}
	var pids []string
	for ps.Next() {
		var id string
		if err := ps.Scan(&id); err != nil {
			ps.Close()
			return err
		}
		pids = append(pids, id)
	}
	ps.Close()
	for _, pid := range pids {
		cols, err := getColumns(tx, pid)
		if err != nil {
			return err
		}
		if len(cols) == 0 || slices.ContainsFunc(cols, func(c Column) bool { return c.Role != "" }) {
			continue
		}
		if _, err := tx.Exec(`UPDATE columns SET role=? WHERE project=? AND id=?`, RoleDone, pid, cols[len(cols)-1].ID); err != nil {
			return err
		}
		id := RoleClosed
		for i := 2; slices.ContainsFunc(cols, func(c Column) bool { return c.ID == id }); i++ {
			id = fmt.Sprintf("%s-%d", RoleClosed, i)
		}
		if _, err := tx.Exec(`UPDATE columns SET pos=pos+1 WHERE project=?`, pid); err != nil {
			return err
		}
		if err := insertColumn(tx, pid, closedColumn(id), 0); err != nil {
			return err
		}
	}
	if err := putMeta(tx, key, 1); err != nil {
		return err
	}
	if err := d.commit(tx, ""); err != nil {
		return err
	}
	d.nudgeSync()
	return nil
}

func closedColumn(id string) Column {
	return Column{ID: id, Name: "Not planned", Color: "#7f848e", Role: RoleClosed}
}

// Close pushes the last edits to the remote (if any), releases remote resources and closes the database.
// A failed push is returned, so `state import` into a remote reports it.
func (d *DB) Close() error {
	var perr error
	if d.sync != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		d.mu.Lock()
		if perr = d.sync.Push(ctx); perr != nil {
			perr = fmt.Errorf("storage %s: final push: %w", d.syncSt.Remote, perr)
		}
		if r, ok := d.sync.(releaser); ok {
			r.release(ctx)
		}
		d.mu.Unlock()
	}
	return errors.Join(perr, d.db.Close())
}

// Me is the human the web UI acts as (the OS user who started the server).
func (d *DB) Me() string { return d.me }

// ensureMembers seeds the default agents once and adds the local user
// (who may be new to a database synced from another machine).
func (d *DB) ensureMembers(me string) error {
	var n int
	if err := d.db.QueryRow(`SELECT count(*) FROM members`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		for i, m := range []Member{{Name: "claude", Color: "#d97757", Agent: true}, {Name: "codex", Color: "#10a37f", Agent: true}} {
			if _, err := d.db.Exec(`INSERT INTO members(name,color,agent,pos) VALUES (?,?,?,?) ON CONFLICT(name) DO NOTHING`, m.Name, m.Color, m.Agent, i+1); err != nil {
				return err
			}
		}
	}
	if err := d.db.QueryRow(`SELECT count(*) FROM members WHERE name=?`, me).Scan(&n); err != nil || n > 0 {
		return err
	}
	// ON CONFLICT: two servers starting at once on a shared Postgres both get here
	_, err := d.db.Exec(`INSERT INTO members(name,color,agent,pos) VALUES (?,?,0,0) ON CONFLICT(name) DO NOTHING`, me, "#c678dd")
	return err
}

// Redact keeps only a URL's scheme and host, for showing a secret URL (it may hold a password or token).
func Redact(raw string) string { return redactURL(raw) }

// redactURL keeps only scheme and host, so tokens or query strings never reach logs or the UI.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err == nil && u.Scheme == "file" {
		return "file://" + u.Path // a local path holds no secret
	}
	if err != nil || u.Host == "" {
		return "(invalid url)"
	}
	return u.Scheme + "://" + u.Host
}

// SyncRemote is the redacted remote (scheme://host), or "" when sync is off.
func (d *DB) SyncRemote() string { return d.syncSt.Remote }

func (d *DB) syncStatus() *SyncStatus {
	if d.sync == nil {
		return nil
	}
	d.stMu.Lock()
	st := d.syncSt
	d.stMu.Unlock()
	if err := d.writable(); err != nil {
		st.ReadOnly = err.Error()
	}
	return &st
}

// RunSync pushes local changes and pulls remote ones every interval (and shortly
// after local writes) until ctx ends. Remote changes are broadcast so UIs refresh.
func (d *DB) RunSync(ctx context.Context) {
	if d.sync == nil {
		return
	}
	tick := time.NewTicker(d.syncCfg.Interval)
	defer tick.Stop()
	for {
		d.syncOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-d.pushSoon:
			time.Sleep(time.Second) // batch bursts of edits
		}
	}
}

func (d *DB) syncOnce(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	d.mu.Lock()
	err := d.sync.Push(ctx)
	pulled := false
	if err == nil {
		pulled, err = d.sync.Pull(ctx)
	}
	d.mu.Unlock()
	now := time.Now().UnixMilli()
	d.stMu.Lock()
	if err != nil {
		d.syncSt.Error = err.Error() // offline is fine: local writes keep working and push later
	} else {
		d.syncSt.Error, d.syncSt.LastPush, d.syncSt.LastPull = "", now, now
	}
	d.stMu.Unlock()
	if pulled {
		d.pulled()
	}
}

// pulled follows a pull that brought changes: rows changed on every board without a local write.
func (d *DB) pulled() {
	d.reconcileAll()
	d.publish("", Event{T: time.Now().UnixMilli(), Who: "sync", Via: "sync", Action: "pulled remote changes"})
}

// pullBeforeID narrows the window in which two synced machines pick the same task number.
// ponytail: still racy if both create within one sync round trip; per-machine id ranges if that ever bites.
// Only Turso needs it: the object adapter has one writer, so its counter can't race.
func (d *DB) pullBeforeID() {
	sdb, ok := d.sync.(*turso.TursoSyncDb)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	d.mu.Lock()
	changed, err := sdb.Pull(ctx) // offline: carry on with the local counter
	d.mu.Unlock()
	if err == nil && changed { // the next sync won't see these again
		d.pulled()
	}
}

func (d *DB) publish(project string, e Event) {
	if d.Notify != nil {
		d.Notify(project, e)
	}
}

func (d *DB) nudgeSync() {
	if d.pushSoon != nil {
		select {
		case d.pushSoon <- struct{}{}:
		default:
		}
	}
}

// Touch records that an agent just used MCP.
func (d *DB) Touch(agent string) {
	d.stMu.Lock()
	d.seen[agent] = time.Now().UnixMilli()
	d.stMu.Unlock()
}

func (d *DB) seenCopy() map[string]int64 {
	d.stMu.Lock()
	defer d.stMu.Unlock()
	return maps.Clone(d.seen)
}

// ---------- projects ----------

func (d *DB) Projects() ([]Project, error) {
	rows, err := d.db.Query(`SELECT id,name,dir,created FROM projects ORDER BY lower(name)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Project{}
	for rows.Next() {
		var p Project
		if err := rows.Scan(&p.ID, &p.Name, &p.Dir, &p.Created); err != nil {
			return nil, err
		}
		d.stMu.Lock()
		if dir, ok := d.localDir[p.ID]; ok {
			p.Dir = dir // this machine's checkout (watch matches on it)
		}
		d.stMu.Unlock()
		out = append(out, p)
	}
	return out, rows.Err()
}

// Project returns the board for id.
func (d *DB) Project(id string) (*Store, error) {
	var n int
	if err := d.db.QueryRow(`SELECT count(*) FROM projects WHERE id=?`, id).Scan(&n); err != nil {
		return nil, err
	}
	if n == 0 {
		ps, _ := d.Projects()
		ids := make([]string, len(ps))
		for i, p := range ps {
			ids[i] = p.ID
		}
		return nil, fmt.Errorf("unknown project %q; valid: %s", id, strings.Join(ids, ", "))
	}
	return &Store{DB: d, pid: id}, nil
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

// AddProject creates a project with a default board. dir may be empty.
func (d *DB) AddProject(name, dir string) (Project, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Project{}, errors.New("project name is required")
	}
	origin := gitOrigin(dir)
	if p, had, ok := d.findProject(d.db, dir, origin); ok {
		d.rememberDir(p.ID, dir)
		if origin != "" && had == "" { // backfill projects registered before origins were kept; a read-only server skips it
			_ = d.write(func(tx *sql.Tx) (string, Event, error) {
				_, err := tx.Exec(`UPDATE projects SET origin=? WHERE id=? AND origin=''`, origin, p.ID)
				return "", Event{}, err
			})
		}
		return p, nil
	}
	base := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if base == "" {
		base = "project"
	}
	base = base[:min(len(base), 32)]
	p := Project{Name: name, Dir: dir, Created: time.Now().UnixMilli()}
	found := false
	err := d.write(func(tx *sql.Tx) (string, Event, error) {
		// Again inside the write: on a shared Postgres another server may have registered this repo since the
		// lookup above, and its write committed before ours could start.
		if q, _, ok := d.findProject(tx, dir, origin); ok {
			p, found = q, true
			return "", Event{}, nil
		}
		p = Project{Name: name, Dir: dir, Created: p.Created}
		p.ID = base
		for n := 2; ; n++ {
			var c int
			if err := tx.QueryRow(`SELECT count(*) FROM projects WHERE id=?`, p.ID).Scan(&c); err != nil {
				return "", Event{}, err
			}
			if c == 0 {
				break
			}
			p.ID = fmt.Sprintf("%s-%d", base, n)
		}
		if _, err := tx.Exec(`INSERT INTO projects (id,name,dir,created,origin) VALUES (?,?,?,?,?)`, p.ID, p.Name, p.Dir, p.Created, origin); err != nil {
			return "", Event{}, err
		}
		return p.ID, Event{Who: d.me, Via: "ui", Action: "created project", Detail: p.Name}, seedProject(tx, p.ID)
	})
	if err == nil && found {
		d.rememberDir(p.ID, dir)
	} else if err == nil {
		d.setDir(p.ID, dir) // a new project: a folder left from a removed one with the same id must not win
		d.publish("", Event{T: time.Now().UnixMilli(), Who: d.me, Via: "ui", Action: "projects changed"})
	}
	return p, err
}

func seedProject(tx *sql.Tx, pid string) error {
	cols := []Column{closedColumn(RoleClosed), {ID: "todo", Name: "Todo", Color: "#61afef"}, {ID: "doing", Name: "In Progress", Color: "#d19a66", WIP: 3},
		{ID: "review", Name: "Review", Color: "#e5c07b"}, {ID: "done", Name: "Done", Color: "#98c379", Role: RoleDone}}
	for i, c := range cols {
		if err := insertColumn(tx, pid, c, i); err != nil {
			return err
		}
	}
	for i, l := range []Label{{Name: "bug", Color: "#e06c75"}, {Name: "feature", Color: "#61afef"}, {Name: "docs", Color: "#7f848e"}, {Name: "chore", Color: "#56b6c2"}} {
		if _, err := tx.Exec(`INSERT INTO labels VALUES (?,?,?,?)`, pid, l.Name, l.Color, i); err != nil {
			return err
		}
	}
	// Default: plans and tickets also live in the project's repo. A project without a folder yet writes
	// nothing until it gets one.
	st := Settings{Prefix: "KB", DefaultCol: "todo", Storage: StorageFiles,
		Perms: map[string]bool{"create": true, "edit": true, "move": true, "finish": false, "close": false, "comment": true, "delete": false}}
	return putMeta(tx, "settings:"+pid, st)
}

// RenameProject changes a project's display name. The id stays, so board URLs and MCP ?project= links keep working.
func (d *DB) RenameProject(id, name string) error {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 {
		return errors.New("project name must be 1-64 characters")
	}
	err := d.write(func(tx *sql.Tx) (string, Event, error) {
		var old string
		if err := tx.QueryRow(`SELECT name FROM projects WHERE id=?`, id).Scan(&old); err != nil {
			return "", Event{}, fmt.Errorf("unknown project %q", id)
		}
		_, err := tx.Exec(`UPDATE projects SET name=? WHERE id=?`, name, id)
		return id, Event{Who: d.me, Via: "ui", Action: "renamed project", Detail: old + " → " + name}, err
	})
	if err == nil {
		d.publish("", Event{T: time.Now().UnixMilli(), Who: d.me, Via: "ui", Action: "projects changed"})
	}
	return err
}

// RemoveProject deletes a project and everything in it.
func (d *DB) RemoveProject(id string) error {
	st, _ := getSettings(d.db, id) // gone after the delete
	err := d.write(func(tx *sql.Tx) (string, Event, error) {
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM projects`).Scan(&n); err != nil {
			return "", Event{}, err
		}
		if n <= 1 {
			return "", Event{}, errors.New("can't remove the last project")
		}
		err := deleteProject(tx, id)
		return "", Event{}, err // no event row: the project is gone
	})
	if err == nil {
		d.forgetDir(id)
		d.unmirror(id, st.Storage)
		d.publish("", Event{T: time.Now().UnixMilli(), Who: d.me, Via: "ui", Action: "projects changed"})
	}
	return err
}

// reconcile brings what project pid keeps outside its database in line with its board: ticket files, a file
// for every plan without one, and the plan mirror. It runs after every write and sync pull, so no write path has
// to remember it; each part reads the project's settings and does nothing when its mode is off. Failures are
// logged, never returned: the write already succeeded. A plan's own edits are written to its file by SetPlan,
// inside the transaction, where it can check the file didn't move on first.
func (d *DB) reconcile(pid string) {
	d.linkPlanFiles(pid) // first: ticket and story files name the plan files it links
	d.exportTickets(pid)
	d.mirror(pid)
}

// reconcileAll runs reconcile for every project.
func (d *DB) reconcileAll() {
	ps, err := d.Projects()
	if err != nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, p := range ps {
		d.reconcile(p.ID)
	}
}

// write runs fn in a transaction; when fn returns a project and an event with an Action,
// the event is recorded for that project and broadcast after commit.
func (d *DB) write(fn func(tx *sql.Tx) (string, Event, error)) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	// Read-only while another process holds the object adapter's lock: refuse before running the
	// write. Checked under d.mu, because a sync round holding it can lose the lock.
	if err := d.writable(); err != nil {
		return err
	}
	var (
		pid string
		e   Event
		err error
	)
	for attempt := 0; ; attempt++ {
		pid, e, err = d.writeTx(fn)
		if err == nil || !retryable(err) || attempt == 8 {
			break
		}
		// Another server's transaction won the race: rerun ours on the new state.
		time.Sleep(time.Duration(5+rand.IntN(20<<attempt)) * time.Millisecond)
	}
	if err != nil {
		return err
	}
	if pid != "" {
		d.reconcile(pid) // still under d.mu, so files are written in commit order
	}
	if e.Action != "" {
		d.publish(pid, e)
	}
	d.nudgeSync()
	return nil
}

// begin starts a write transaction. On Postgres it first waits its turn behind other servers' writes.
func (d *DB) begin() (*sql.Tx, error) {
	tx, err := d.db.Begin()
	if err != nil {
		return nil, err
	}
	if q, ok := d.sync.(queuer); ok {
		if err := q.queue(tx); err != nil {
			tx.Rollback()
			return nil, err
		}
	}
	return tx, nil
}

// writeTx runs fn and records its event in one transaction.
func (d *DB) writeTx(fn func(tx *sql.Tx) (string, Event, error)) (string, Event, error) {
	tx, err := d.begin()
	if err != nil {
		return "", Event{}, err
	}
	defer tx.Rollback()
	pid, e, err := fn(tx)
	if err != nil {
		return "", Event{}, err
	}
	if e.Action != "" {
		e.T = time.Now().UnixMilli()
		// RETURNING works in SQLite and Postgres; pgx has no LastInsertId.
		err := tx.QueryRow(`INSERT INTO events(project,t,who,via,action,task_id,detail) VALUES (?,?,?,?,?,?,?) RETURNING id`, pid, e.T, e.Who, e.Via, e.Action, e.TaskID, e.Detail).Scan(&e.ID)
		if err != nil {
			return "", Event{}, err
		}
	}
	scope := pid
	if e.everywhere {
		scope = ""
	}
	if err := d.commit(tx, scope); err != nil {
		return "", Event{}, err
	}
	if r, ok := d.sync.(recorder); ok && e.ID != 0 {
		r.recorded(e.ID)
	}
	return pid, e, nil
}

// ---------- search across every project ----------

type Hit struct {
	Project     string   `json:"project"`
	ProjectName string   `json:"projectName"`
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Column      string   `json:"column"`
	ColumnName  string   `json:"columnName"`
	Priority    string   `json:"priority"`
	Assignee    string   `json:"assignee,omitempty"`
	Labels      []string `json:"labels"`
	Human       bool     `json:"human,omitempty"`
	Updated     int64    `json:"updated"`
	Where       string   `json:"where,omitempty"`   // field the best text match was in
	Snippet     string   `json:"snippet,omitempty"` // context around a description/comment match
	Story       bool     `json:"story,omitempty"`   // a story, not a task: no column, priority or assignee
	score       int
}

// query is a parsed search: free text terms plus field filters.
type query struct {
	terms                                  []string
	label, who, col, prio, project, status []string
}

// parseQuery understands label:x  #x  @who  assignee:x  col:x  prio:x  p:x  project:x  is:open|done|closed|human|agent|unassigned|overdue
func parseQuery(q string) query {
	var out query
	for _, f := range strings.Fields(strings.ToLower(q)) {
		k, v, ok := strings.Cut(f, ":")
		switch {
		case strings.HasPrefix(f, "@") && len(f) > 1:
			out.who = append(out.who, f[1:])
		case strings.HasPrefix(f, "#") && len(f) > 1:
			out.label = append(out.label, f[1:])
		case ok && v != "" && (k == "label" || k == "l"):
			out.label = append(out.label, v)
		case ok && v != "" && (k == "assignee" || k == "a"):
			out.who = append(out.who, v)
		case ok && v != "" && (k == "col" || k == "column" || k == "status" || k == "in"):
			out.col = append(out.col, v)
		case ok && v != "" && (k == "prio" || k == "priority" || k == "p"):
			out.prio = append(out.prio, v)
		case ok && v != "" && (k == "project" || k == "proj"):
			out.project = append(out.project, v)
		case ok && v != "" && k == "is":
			out.status = append(out.status, v)
		default:
			out.terms = append(out.terms, f)
		}
	}
	return out
}

func anyPrefix(vals []string, fn func(string) bool) bool {
	if len(vals) == 0 {
		return true
	}
	return slices.ContainsFunc(vals, fn)
}

func snippet(text, term string) string {
	lt := strings.ToLower(text)
	i := strings.Index(lt, term)
	if i < 0 {
		return ""
	}
	start, end := max(0, i-50), min(len(text), i+len(term)+70)
	s := strings.Join(strings.Fields(text[start:end]), " ")
	if start > 0 {
		s = "…" + s
	}
	if end < len(text) {
		s += "…"
	}
	return s
}

// Search ranks tasks and stories in every project (filters on task fields leave stories out). An empty query returns recently updated tasks.
// ponytail: scans all tasks in memory; fine for thousands, add FTS if boards get huge.
func (d *DB) Search(raw string, limit int) ([]Hit, error) {
	q := parseQuery(raw)
	projs, err := d.Projects()
	if err != nil {
		return nil, err
	}
	members, err := getMembers(d.db)
	if err != nil {
		return nil, err
	}
	hits := []Hit{}
	for _, p := range projs {
		if !anyPrefix(q.project, func(v string) bool {
			return strings.HasPrefix(p.ID, v) || strings.HasPrefix(strings.ToLower(p.Name), v)
		}) {
			continue
		}
		cols, err := getColumns(d.db, p.ID)
		if err != nil {
			return nil, err
		}
		tasks, err := searchTasks(d.db, p.ID, len(q.terms) > 0)
		if err != nil {
			return nil, err
		}
		stories := map[string]bool{} // searched as tasks with only the fields a story has
		if (len(q.terms) > 0 || len(q.label) > 0) && len(q.who)+len(q.col)+len(q.prio)+len(q.status) == 0 {
			sts, err := getStories(d.db, p.ID, nil)
			if err != nil {
				return nil, err
			}
			for _, st := range sts {
				stories[st.ID] = true
				tasks = append(tasks, Task{ID: st.ID, Title: st.Title, Description: st.Description, Labels: st.Labels, Updated: st.Updated})
			}
		}
		fin := Finished(cols)
		done, _ := DoneColumn(cols)
		closed, _ := ClosedColumn(cols)
		colName := map[string]string{}
		for _, c := range cols {
			colName[c.ID] = c.Name
		}
		for _, t := range tasks {
			cname := strings.ToLower(colName[t.Column])
			if !anyPrefix(q.label, func(v string) bool {
				return slices.ContainsFunc(t.Labels, func(l string) bool { return strings.HasPrefix(strings.ToLower(l), v) })
			}) || !anyPrefix(q.who, func(v string) bool {
				return v == "none" && t.Assignee == "" || t.Assignee != "" && strings.HasPrefix(t.Assignee, v)
			}) ||
				!anyPrefix(q.col, func(v string) bool { return strings.HasPrefix(t.Column, v) || strings.HasPrefix(cname, v) }) ||
				!anyPrefix(q.prio, func(v string) bool { return strings.HasPrefix(t.Priority, v) }) ||
				!anyPrefix(q.status, func(v string) bool {
					switch v {
					case "open":
						return !fin[t.Column]
					case "done":
						return t.Column == done.ID
					case "closed":
						return closed.ID != "" && t.Column == closed.ID
					case "human":
						return t.Human
					case "agent":
						return slices.ContainsFunc(members, func(m Member) bool { return m.Name == t.Assignee && m.Agent })
					case "unassigned":
						return t.Assignee == ""
					case "overdue":
						return t.Due != "" && !fin[t.Column] && t.Due < time.Now().Format("2006-01-02")
					}
					return false
				}) {
				continue
			}
			h := Hit{Project: p.ID, ProjectName: p.Name, ID: t.ID, Title: t.Title, Column: t.Column, ColumnName: colName[t.Column],
				Priority: t.Priority, Assignee: t.Assignee, Labels: t.Labels, Human: t.Human, Updated: t.Updated, Story: stories[t.ID]}
			matched := true
			for _, term := range q.terms {
				id, title, desc := strings.ToLower(t.ID), strings.ToLower(t.Title), strings.ToLower(t.Description)
				best := 0
				switch {
				case id == term:
					best, h.Where = 100, "id"
				case strings.ToLower(t.PlanID) == term:
					best, h.Where = 100, "plan id"
				case strings.HasPrefix(id, term):
					best = 40
				}
				if strings.Contains(title, term) {
					sc := 12
					if strings.HasPrefix(title, term) || strings.Contains(title, " "+term) {
						sc = 18 // word start
					}
					best = max(best, sc)
				}
				if slices.ContainsFunc(t.Labels, func(l string) bool { return strings.Contains(strings.ToLower(l), term) }) {
					best = max(best, 6)
				}
				if best == 0 && strings.Contains(desc, term) {
					best, h.Where, h.Snippet = 4, "description", snippet(t.Description, term)
				}
				if best == 0 {
					for _, c := range t.Comments {
						if strings.Contains(strings.ToLower(c.Text), term) {
							best, h.Where, h.Snippet = 2, "comment by "+c.Who, snippet(c.Text, term)
							break
						}
					}
				}
				if best == 0 {
					matched = false
					break
				}
				h.score += best
			}
			if !matched {
				continue
			}
			if !fin[t.Column] {
				h.score++ // open work first on ties
			}
			hits = append(hits, h)
		}
	}
	slices.SortStableFunc(hits, func(a, b Hit) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(b.Updated, a.Updated))
	})
	return hits[:min(len(hits), limit)], nil
}

// searchTasks loads only the task fields Search reads, in board order.
// Description and comments are only needed (and loaded) when there are text terms.
func searchTasks(q querier, pid string, text bool) ([]Task, error) {
	descr := "''"
	if text {
		descr = "descr"
	}
	rows, err := q.Query(`SELECT id,title,`+descr+`,col,priority,assignee,due,labels,updated,human,plan_id FROM tasks WHERE project=? ORDER BY pos`, pid)
	if err != nil {
		return nil, err
	}
	var out []Task
	for rows.Next() {
		var t Task
		var labels string
		if err := rows.Scan(&t.ID, &t.Title, &t.Description, &t.Column, &t.Priority, &t.Assignee, &t.Due, &labels, &t.Updated, &t.Human, &t.PlanID); err != nil {
			rows.Close()
			return nil, err
		}
		json.Unmarshal([]byte(labels), &t.Labels)
		if t.Labels == nil {
			t.Labels = []string{}
		}
		out = append(out, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil || !text {
		return out, err
	}
	cm, err := commentsByItem(q, pid)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Comments = commentsOf(cm, out[i].ID, out[i].PlanID)
	}
	return out, nil
}

func putMeta(q querier, key string, v any) error {
	_, err := q.Exec(`INSERT INTO meta(key,value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, jsonStr(v))
	return err
}
