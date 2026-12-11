// Command agent-kanban serves kanban boards for every project from one local Turso
// database, with a web UI and an MCP endpoint for coding agents.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Rishang/agent-kanban/internal/api"
	"github.com/Rishang/agent-kanban/internal/mcpserver"
	"github.com/Rishang/agent-kanban/internal/store"
	"github.com/Rishang/agent-kanban/web"
)

var version = "dev" // set with -ldflags "-X main.version=..."

const usage = `agent-kanban — kanban boards for humans and coding agents

Usage:
  agent-kanban [serve] [--addr 127.0.0.1:7777] [--db FILE]
      Start the server and register the current project (git root, or this folder).
      If a server is already running, just register the project with it.
  agent-kanban watch --agent NAME [--project ID] [--task KB-12,...] [--addr ADDR]
      Print one line per board comment that @mentions NAME or @agent (for Claude Code's Monitor tool, pi or opencode).
  agent-kanban state export|import|migrate ...
      Move a whole board between storage backends as canonical JSON (run "agent-kanban state" for details).
  agent-kanban version

Everything lives in the config folder ($AGENT_KANBAN_CONFIG_PATH, default ~/.config/agent-kanban; a board in ~/.config/kanban is moved there on the next start):
  kanban.db       every project's board
  settings.json   addr, user, syncInterval
  .env            secrets: AGENT_KANBAN_TURSO_URL, AGENT_KANBAN_TURSO_TOKEN (optional sync: Turso Cloud or a self-hosted tursodb --sync-server), AGENT_KANBAN_STATE (optional: postgres://… shared by a team, or object storage s3://bucket/prefix / file:///path with one writer at a time), AGENT_KANBAN_SUPABASE_URL/_KEY (optional plan and ticket mirror), AGENT_KANBAN_TOKEN (optional bearer token for /mcp and /utcp)

Precedence: flags > environment variables > .env > settings.json.
`

// Settings is settings.json in the config folder.
type Settings struct {
	Addr         string `json:"addr"`
	User         string `json:"user,omitempty"` // defaults to the OS user
	SyncInterval string `json:"syncInterval"`
}

func main() {
	// ponytail: a local single-user board never needs more than 2 cores; halves OS threads (16 → 8).
	// GOMAXPROCS in the environment still wins.
	if os.Getenv("GOMAXPROCS") == "" {
		runtime.GOMAXPROCS(min(2, runtime.NumCPU()))
	}
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve(args)
	case "skill":
		err = syncSkill(args)
	case "watch":
		err = watch(args)
	case "state":
		err = stateCmd(args)
	case "version":
		fmt.Println(version)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// configDir returns (and creates) the config folder: $AGENT_KANBAN_CONFIG_PATH, else ~/.config/agent-kanban.
// Until serve has moved it (moveLegacyConfig), a board from before the rename is still in ~/.config/kanban:
// that folder is used then.
func configDir() (string, error) {
	dir := os.Getenv("AGENT_KANBAN_CONFIG_PATH")
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(base, "agent-kanban")
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			if fi, err := os.Stat(filepath.Join(base, "kanban")); err == nil && fi.IsDir() {
				dir = filepath.Join(base, "kanban")
			}
		}
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return dir, os.MkdirAll(dir, 0o700)
}

// loadSettings reads settings.json, writing defaults on first run.
func loadSettings(dir string) (Settings, error) {
	st := Settings{Addr: "127.0.0.1:7777", SyncInterval: "30s"}
	p := filepath.Join(dir, "settings.json")
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		b, _ = json.MarshalIndent(st, "", "  ")
		return st, os.WriteFile(p, append(b, '\n'), 0o600)
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, fmt.Errorf("%s: %w", p, err)
	}
	return st, nil
}

const envTemplate = `# agent-kanban secrets. Real environment variables win over this file.
# Optional sync for every project: Turso Cloud (libsql://..., token required)
# or a self-hosted "tursodb --sync-server" (http://host:8080, token optional):
# AGENT_KANBAN_TURSO_URL=libsql://my-kanban-myorg.turso.io
# AGENT_KANBAN_TURSO_TOKEN=
# Or keep the board in object storage instead (one writer at a time; other machines read-only):
# AGENT_KANBAN_STATE=s3://my-bucket/kanban?region=eu-west-1        (AWS S3)
# AGENT_KANBAN_STATE=s3://kanban/team?endpoint=http://127.0.0.1:9000 (RustFS, MinIO, R2: path-style)
# AGENT_KANBAN_STATE=file:///mnt/s3files/kanban                     (a folder or an AWS S3 Files mount)
# Or a shared Postgres for teams (every server writes; Supabase: Project Settings -> Database -> connection string):
# AGENT_KANBAN_STATE=postgres://user:pass@host:5432/kanban?sslmode=require
# AGENT_KANBAN_S3_ACCESS_KEY_ID=      (else AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY / AWS_SESSION_TOKEN)
# AGENT_KANBAN_S3_SECRET_ACCESS_KEY=
# Optional Supabase mirror of plans and tickets (Settings -> Storage -> Supabase): the project URL and a service_role/secret key.
# AGENT_KANBAN_SUPABASE_URL=https://<ref>.supabase.co
# AGENT_KANBAN_SUPABASE_KEY=
# AGENT_KANBAN_SUPABASE_TABLE=kanban_plans
# AGENT_KANBAN_SUPABASE_TICKETS_TABLE=kanban_tickets
# Turn cloud sync off without forgetting the settings above (Settings -> Data -> Cloud sync):
# AGENT_KANBAN_SYNC=off
# Optional auth for agents (off when unset): /mcp and /utcp then need "Authorization: Bearer <token>".
# AGENT_KANBAN_TOKEN=
`

// moveLegacyConfig renames ~/.config/kanban to ~/.config/agent-kanban. serve calls it once it holds the
// listen port and before it opens the database, so no other agent-kanban server has the files open.
func moveLegacyConfig(dir string) string {
	base, err := os.UserConfigDir()
	if err != nil || os.Getenv("AGENT_KANBAN_CONFIG_PATH") != "" || dir != filepath.Join(base, "kanban") {
		return dir
	}
	to := filepath.Join(base, "agent-kanban")
	if err := os.Rename(dir, to); err != nil {
		fmt.Fprintf(os.Stderr, "warning: keeping the config in %s: can't move it to %s: %v\n", dir, to, err)
		return dir
	}
	fmt.Printf("config moved: %s → %s\n", dir, to)
	return to
}

// envSnapshot is the environment's value of every data setup key, before .env is loaded: those win over
// .env, so the board shows them as set elsewhere.
func envSnapshot() map[string]string {
	m := map[string]string{}
	for _, k := range setupKeys {
		if v := os.Getenv(k.Key); v != "" {
			m[k.Key] = v
		}
	}
	return m
}

func serve(args []string) error {
	dir, err := configDir()
	if err != nil {
		return err
	}
	realEnv := envSnapshot()
	envPath := filepath.Join(dir, ".env")
	if _, err := os.Stat(envPath); os.IsNotExist(err) {
		os.WriteFile(envPath, []byte(envTemplate), 0o600)
	}
	if err := loadEnvFile(envPath); err != nil {
		return err
	}
	warnLegacyEnv()
	st, err := loadSettings(dir)
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("addr", envOr("AGENT_KANBAN_ADDR", st.Addr), "listen address (loopback only)")
	dbPath := fs.String("db", envOr("AGENT_KANBAN_DB", filepath.Join(dir, "kanban.db")), "database file")
	fs.Parse(args)

	projDir, projName := currentProject()

	// Listen first: if a server already runs, register this project with it and exit.
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		if p, rerr := registerWithRunning(*addr, projName, projDir); rerr == nil {
			fmt.Printf("agent-kanban is already running at http://%s\n  project  %s (%s)\n  board    http://%s/#%s\n  mcp      http://%s/mcp?agent=<name>&project=%s\n  utcp     http://%s/utcp?agent=<name>&project=%s\n",
				*addr, p.Name, p.ID, *addr, p.ID, *addr, p.ID, *addr, p.ID)
			return nil
		}
		return err
	}

	if moved := moveLegacyConfig(dir); moved != dir {
		if *dbPath == filepath.Join(dir, "kanban.db") {
			*dbPath = filepath.Join(moved, "kanban.db")
		}
		dir, envPath = moved, filepath.Join(moved, ".env")
	}
	sc, err := syncConfig(st)
	if err != nil {
		return err
	}
	me := st.User
	if me == "" {
		me = currentUser()
	}
	d, err := store.Open(*dbPath, me, sc)
	if err != nil {
		if strings.Contains(err.Error(), "locked") {
			return fmt.Errorf("%s is already open by another agent-kanban process: %w", *dbPath, err)
		}
		if sc != nil && os.Getenv("AGENT_KANBAN_STATE") != "" {
			return fmt.Errorf("%w\n\nCheck AGENT_KANBAN_STATE, the bucket's credentials and the network, or unset it (env or %s) to run local-only", err, envPath)
		}
		if sc != nil {
			return fmt.Errorf("%w\n\nTurso sync must reach the remote when it first sets up %s. Check the URL, token and network,\nor unset AGENT_KANBAN_TURSO_URL (env or %s) to run local-only", err, *dbPath, envPath)
		}
		return err
	}
	defer d.Close()
	p, err := d.AddProject(projName, projDir) // returns the existing project for this folder
	readOnly := errors.Is(err, store.ErrReadOnly)
	if err != nil && !readOnly {
		return err
	}
	var defPID atomic.Value // MCP's default project: this folder's, once it is registered
	defPID.Store(p.ID)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	base := "http://" + ln.Addr().String()
	srv := &http.Server{
		Handler:           api.Handler(d, web.FS, mcpserver.Handler(d, func() string { return defPID.Load().(string) }, version, base), setupHandler(envPath, realEnv)),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx }, // ends SSE streams on shutdown
	}
	if readOnly {
		// Another machine holds the object storage lock: serve its boards read-only, and register this folder
		// (and make it MCP's default) as soon as this server takes the lock over. Never default to some
		// other project: agents started here would write into it.
		fmt.Printf("agent-kanban %s\n  board    %s\n  note     %v\n           %s is registered when the lock frees; until then agents need ?project=<id>\n  config   %s\n",
			version, base, err, projName, dir)
		go func() {
			for t := time.NewTicker(10 * time.Second); ; {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
				if d.Writable() != nil {
					continue // still read-only: don't run git or the lookups for nothing
				}
				if p, err := d.AddProject(projName, projDir); err == nil {
					defPID.Store(p.ID)
					fmt.Printf("  project  %s (%s) registered: this server now holds the storage lock\n  mcp      %s/mcp?agent=<name>&project=%s\n", p.Name, p.ID, base, p.ID)
					return
				}
			}
		}()
	} else {
		fmt.Printf("agent-kanban %s\n  board    %s/#%s\n  project  %s (%s)\n  mcp      %s/mcp?agent=<name>&project=%s\n  utcp     %s/utcp?agent=<name>&project=%s\n  config   %s\n",
			version, base, p.ID, p.Name, p.ID, base, p.ID, base, p.ID, dir)
	}
	if sc != nil {
		fmt.Printf("  storage  %s, synced every %s\n", d.SyncRemote(), sc.Interval)
		go d.RunSync(ctx)
	}

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}

// currentProject is the git root above the working directory, or the working directory.
func currentProject() (dir, name string) {
	wd, err := os.Getwd()
	if err != nil {
		return "", "project"
	}
	for d := wd; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d, filepath.Base(d)
		}
		if filepath.Dir(d) == d {
			return wd, filepath.Base(wd)
		}
	}
}

// registerWithRunning adds this project to a agent-kanban already listening on addr.
func registerWithRunning(addr, name, dir string) (store.Project, error) {
	var p store.Project
	body, _ := json.Marshal(map[string]string{"name": name, "dir": dir})
	c := http.Client{Timeout: 5 * time.Second}
	resp, err := c.Post("http://"+addr+"/api/projects/add", "application/json", bytes.NewReader(body))
	if err != nil {
		return p, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return p, fmt.Errorf("register project: %s", resp.Status)
	}
	return p, json.NewDecoder(resp.Body).Decode(&p)
}

// syncConfig returns nil (local only) unless AGENT_KANBAN_TURSO_URL or AGENT_KANBAN_STATE is set.
// AGENT_KANBAN_STATE keeps the board in object storage (s3://bucket/prefix, file:///path); see internal/store/adapter.go.
func syncConfig(st Settings) (*store.SyncConfig, error) {
	u, state := os.Getenv("AGENT_KANBAN_TURSO_URL"), os.Getenv("AGENT_KANBAN_STATE")
	if u != "" && state != "" {
		return nil, errors.New("set AGENT_KANBAN_TURSO_URL or AGENT_KANBAN_STATE, not both: the board lives in one place")
	}
	if u == "" {
		u = state
	}
	if u == "" || os.Getenv("AGENT_KANBAN_SYNC") == "off" { // off: the remote settings stay in .env, unused
		return nil, nil
	}
	tok := os.Getenv("AGENT_KANBAN_TURSO_TOKEN")
	// Turso Cloud always needs a token; a self-hosted `tursodb --sync-server` may run without one.
	if state == "" && tok == "" && (strings.HasPrefix(u, "libsql://") || strings.Contains(u, ".turso.io")) {
		return nil, errors.New("AGENT_KANBAN_TURSO_URL points at Turso Cloud but AGENT_KANBAN_TURSO_TOKEN is empty")
	}
	iv := envOr("AGENT_KANBAN_SYNC_INTERVAL", st.SyncInterval)
	if strings.HasPrefix(u, "postgres") && os.Getenv("AGENT_KANBAN_SYNC_INTERVAL") == "" {
		iv = "2s" // Postgres: a cheap poll that brings other servers' edits to this UI quickly
	}
	every, err := time.ParseDuration(iv)
	if err != nil || every < time.Second {
		return nil, fmt.Errorf("sync interval must be a duration of at least 1s (e.g. 30s), got %q", iv)
	}
	return &store.SyncConfig{URL: u, Token: tok, Interval: every}, nil
}

func syncSkill([]string) error {
	return errors.New("skills are installed with: npx skills add Rishang/agent-kanban")
}

// currentUser is the member name the web UI acts as.
func currentUser() string {
	name := "me"
	if u, err := user.Current(); err == nil && u.Username != "" {
		name = u.Username
	}
	name = regexp.MustCompile(`[^a-z0-9_-]+`).ReplaceAllString(strings.ToLower(name), "-")
	name = strings.Trim(name, "-_")
	if name == "" {
		return "me"
	}
	return name[:min(len(name), 32)]
}
