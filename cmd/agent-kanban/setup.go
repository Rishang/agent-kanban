// Data setup from the board (Settings → Data → Setup): reads and writes the storage settings in the config
// folder's .env (~/.config/agent-kanban/.env, mode 0600). Secrets are write-only: the board learns that one
// is set, never its value. Supabase settings apply at once (the mirror reads them on every send); the board
// backend (Turso, AGENT_KANBAN_STATE, S3 keys, sync interval) is picked at start, so those need a restart.
// The API is loopback-only and JSON-only (api.localOnly), so another site can't post here.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Rishang/agent-kanban/internal/objstore"
	"github.com/Rishang/agent-kanban/internal/store"
	"github.com/jackc/pgx/v5"
)

type setupKey struct {
	Key    string `json:"key"`
	Group  string `json:"group"` // backend | supabase
	Label  string `json:"label"`
	Secret bool   `json:"secret"` // never sent back
	Live   bool   `json:"live"`   // applies without a restart
}

var setupKeys = []setupKey{
	{"AGENT_KANBAN_SYNC", "backend", "Cloud sync (off keeps the settings below, unused)", false, false},
	{"AGENT_KANBAN_STATE", "backend", "Storage URL: postgres://, s3://, file://", true, false},
	{"AGENT_KANBAN_TURSO_URL", "backend", "Turso URL: libsql:// or http://", false, false},
	{"AGENT_KANBAN_TURSO_TOKEN", "backend", "Turso token", true, false},
	{"AGENT_KANBAN_S3_ACCESS_KEY_ID", "backend", "S3 access key id", false, false},
	{"AGENT_KANBAN_S3_SECRET_ACCESS_KEY", "backend", "S3 secret access key", true, false},
	{"AGENT_KANBAN_SYNC_INTERVAL", "backend", "Sync interval (e.g. 30s)", false, false},
	{"AGENT_KANBAN_SUPABASE_URL", "supabase", "Supabase URL", false, true},
	{"AGENT_KANBAN_SUPABASE_KEY", "supabase", "Supabase service_role key", true, true},
	{"AGENT_KANBAN_SUPABASE_TABLE", "supabase", "Plans table (kanban_plans)", false, true},
	{"AGENT_KANBAN_SUPABASE_TICKETS_TABLE", "supabase", "Tickets table (kanban_tickets)", false, true},
}

type setupItem struct {
	setupKey
	Set   bool   `json:"set"`
	Value string `json:"value,omitempty"` // plain settings only
	Hint  string `json:"hint,omitempty"`  // a secret URL's scheme and host
	Env   bool   `json:"env,omitempty"`   // set in the real environment, which wins over .env: not editable here
}

// setupHandler serves GET (the settings) and POST ({key: value}; "" removes it) on /api/config.
// realEnv is the environment as it was before .env was loaded.
func setupHandler(envPath string, realEnv map[string]string) http.Handler {
	var mu sync.Mutex
	restart := false // a backend setting changed since start
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var err error
		if r.URL.Path == "/api/config/test" { // try the settings without saving them
			var in map[string]string
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if err = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err == nil {
				var what string
				if what, err = testSetup(r.Context(), setupValues(envPath, realEnv, in)); err == nil {
					w.Header().Set("Content-Type", "application/json")
					json.NewEncoder(w).Encode(map[string]string{"ok": what})
					return
				}
			}
		} else if r.Method == http.MethodPost {
			var in map[string]string
			if err = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err == nil {
				var again bool
				if again, err = saveSetup(envPath, realEnv, in); again {
					restart = true
				}
			}
		} else if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		file, err := readEnvFile(envPath)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		items := []setupItem{}
		for _, k := range setupKeys {
			it := setupItem{setupKey: k}
			v, inEnv := realEnv[k.Key]
			it.Env = inEnv
			if !inEnv {
				v = file[k.Key]
			}
			it.Set = v != ""
			switch {
			case !k.Secret:
				it.Value = v
			case it.Set && strings.Contains(v, "://"):
				it.Hint = store.Redact(v)
			}
			items = append(items, it)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"path": envPath, "items": items, "restart": restart})
	})
}

// saveSetup checks in, writes it to .env and applies the live settings. restart reports a backend change.
func saveSetup(envPath string, realEnv map[string]string, in map[string]string) (restart bool, err error) {
	file, err := readEnvFile(envPath)
	if err != nil {
		return false, err
	}
	next := func(k string) string { // the value after this save
		if v, ok := in[k]; ok {
			return v
		}
		return file[k]
	}
	for k, v := range in {
		i := slices.IndexFunc(setupKeys, func(s setupKey) bool { return s.Key == k })
		switch {
		case i < 0:
			return false, fmt.Errorf("%s can't be set here", k)
		case realEnv[k] != "":
			return false, fmt.Errorf("%s is set in the server's environment, which wins over .env; change it there", k)
		case strings.ContainsAny(v, "\r\n"):
			return false, fmt.Errorf("%s: one line only", k)
		}
		in[k] = strings.TrimSpace(v)
	}
	for url, secrets := range urlSecrets {
		u, changed := in[url]
		pu, _ := neturl.Parse(u)
		isS3 := pu != nil && strings.EqualFold(pu.Scheme, "s3")
		if !changed || u == "" || u == file[url] || (url == "AGENT_KANBAN_STATE" && !isS3) {
			continue // unchanged, removed, or a URL that doesn't use these secrets
		}
		for _, s := range secrets {
			typed := in[s] != ""
			if !typed && (file[s] != "" || realEnv[s] != "") {
				return false, fmt.Errorf("the URL changed: enter %s again (a saved secret only goes to the URL it was saved with)", s)
			}
		}
	}
	// On the settings as saved, not only on a URL change: a custom (non-AWS) endpoint must have its own keys,
	// else the server would sign its requests with its own AWS_* credentials at the next start.
	if pu, _ := neturl.Parse(next("AGENT_KANBAN_STATE")); pu != nil && strings.EqualFold(pu.Scheme, "s3") && pu.Query().Get("endpoint") != "" {
		for _, s := range urlSecrets["AGENT_KANBAN_STATE"] {
			if next(s) == "" && realEnv[s] == "" {
				return false, fmt.Errorf("an S3 endpoint other than AWS needs its own keys: enter %s", s)
			}
		}
	}
	if v := next("AGENT_KANBAN_SYNC"); v != "" && v != "off" {
		return false, errors.New(`cloud sync is "off" or unset (on)`)
	}
	if s := next("AGENT_KANBAN_STATE"); s != "" {
		if store.KeepsLocalReplica(s) {
			return false, errors.New("that is a Turso URL: put it in Turso URL")
		}
		if err := store.CheckURL(s); err != nil {
			return false, err
		}
		if next("AGENT_KANBAN_TURSO_URL") != "" {
			return false, errors.New("set a Turso URL or a storage URL, not both: the board lives in one place")
		}
	}
	if t := next("AGENT_KANBAN_TURSO_URL"); t != "" && !store.KeepsLocalReplica(t) {
		return false, errors.New("a Turso URL starts with libsql://, https:// or http://")
	}
	if iv := next("AGENT_KANBAN_SYNC_INTERVAL"); iv != "" {
		if d, err := time.ParseDuration(iv); err != nil || d < time.Second {
			return false, fmt.Errorf("sync interval must be a duration of at least 1s (e.g. 30s), got %q", iv)
		}
	}
	if u := next("AGENT_KANBAN_SUPABASE_URL"); u != "" && !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return false, errors.New("the Supabase URL starts with https://")
	}
	if err := updateEnvFile(envPath, in); err != nil {
		return false, err
	}
	for _, k := range setupKeys {
		v, ok := in[k.Key]
		switch {
		case !ok || v == file[k.Key]:
		case k.Live && v == "":
			os.Unsetenv(k.Key)
		case k.Live:
			os.Setenv(k.Key, v)
		default:
			restart = true
		}
	}
	return restart, nil
}

// updateEnvFile sets each key of kv in the .env file at path ("" comments it out), keeping every other line:
// an active KEY= line is replaced; else the line goes right under the template's first "# KEY=" example,
// which stays; else it is appended.
// The file is replaced through a temp file, so a crash never leaves it half-written; it stays 0600.
func updateEnvFile(path string, kv map[string]string) error {
	old, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	lines := strings.Split(strings.TrimRight(string(old), "\n"), "\n")
	done := map[string]bool{}
	keyOf := func(line string) (string, bool) { // the key of KEY=… (active) or # KEY=… (commented)
		l := strings.TrimSpace(line)
		commented := strings.HasPrefix(l, "#")
		l = strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(l, "#")), "export ")
		k, _, ok := strings.Cut(l, "=")
		k = strings.TrimSpace(k)
		if !ok || strings.ContainsAny(k, " \t") {
			return "", false
		}
		return k, !commented
	}
	set := func(k string) string {
		if kv[k] == "" {
			return "# " + k + "="
		}
		return k + "=" + quoteEnv(kv[k])
	}
	for i, line := range lines { // replace active lines
		if k, active := keyOf(line); active && !done[k] {
			if _, ok := kv[k]; ok {
				lines[i], done[k] = set(k), true
			}
		}
	}
	var out []string
	for _, line := range lines { // the rest go under their example
		out = append(out, line)
		if k, active := keyOf(line); !active && !done[k] && kv[k] != "" {
			out, done[k] = append(out, set(k)), true
		}
	}
	lines = out
	for _, k := range slices.Sorted(maps.Keys(kv)) {
		if !done[k] && kv[k] != "" {
			lines = append(lines, set(k))
		}
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".env-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // a no-op once renamed
	_, err = f.WriteString(strings.TrimLeft(strings.Join(lines, "\n"), "\n") + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path) // CreateTemp made it 0600
}

// quoteEnv quotes a value loadEnvFile would otherwise misread (spaces, #, quotes at the ends).
func quoteEnv(v string) string {
	if !strings.ContainsAny(v, " \t#\"'") {
		return v
	}
	if !strings.Contains(v, "'") {
		return "'" + v + "'"
	}
	return `"` + v + `"`
}

// urlSecrets maps each remote URL to the secrets that are sent to it. A saved secret only ever goes to
// the URL it was saved with: change the URL and the secret has to be entered again.
var urlSecrets = map[string][]string{
	"AGENT_KANBAN_TURSO_URL":    {"AGENT_KANBAN_TURSO_TOKEN"},
	"AGENT_KANBAN_STATE":        {"AGENT_KANBAN_S3_ACCESS_KEY_ID", "AGENT_KANBAN_S3_SECRET_ACCESS_KEY"},
	"AGENT_KANBAN_SUPABASE_URL": {"AGENT_KANBAN_SUPABASE_KEY"},
}

// ambientAWS, set in setupValues' result, keeps a test away from the server's AWS_* credentials.
const ambientAWS = "-ambient-aws"

// setupValues is what the settings would be after saving in: the real environment wins, then in, then .env.
func setupValues(envPath string, realEnv, in map[string]string) map[string]string {
	file, _ := readEnvFile(envPath)
	out := map[string]string{}
	for _, k := range setupKeys {
		v, ok := realEnv[k.Key]
		if !ok {
			if v, ok = in[k.Key]; !ok {
				v = file[k.Key]
			}
		}
		out[k.Key] = strings.TrimSpace(v)
	}
	// A saved secret only goes to the remote it was saved for: when the request names another URL, the
	// secrets must come with it, else a test could send the saved token or keys to any host.
	saved := func(k string) string {
		if v, ok := realEnv[k]; ok {
			return strings.TrimSpace(v)
		}
		return strings.TrimSpace(file[k])
	}
	for url, secrets := range urlSecrets {
		if out[url] == saved(url) {
			continue
		}
		if url == "AGENT_KANBAN_STATE" {
			out[ambientAWS] = "no" // nor the server's own AWS_* credentials
		}
		for _, s := range secrets {
			if _, typed := in[s]; !typed {
				out[s] = ""
			}
		}
	}
	return out
}

// testSetup connects to the remote the settings in v name and returns what it reached: Turso runs SELECT 1
// over its HTTP API, Postgres pings, a bucket or folder takes a probe write and delete (the board needs
// to write there, not only read).
func testSetup(ctx context.Context, v map[string]string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if t := v["AGENT_KANBAN_TURSO_URL"]; t != "" {
		if err := store.CheckURL(t); err != nil {
			return "", err
		}
		return store.Redact(t), testTurso(ctx, t, v["AGENT_KANBAN_TURSO_TOKEN"])
	}
	raw := v["AGENT_KANBAN_STATE"]
	if raw == "" {
		return "", errors.New("no remote set: nothing to test")
	}
	if err := store.CheckURL(raw); err != nil {
		return "", err
	}
	if strings.HasPrefix(raw, "postgres") {
		c, err := pgx.Connect(ctx, raw)
		if err != nil {
			return "", err
		}
		defer c.Close(context.Background())
		return store.Redact(raw), c.Ping(ctx)
	}
	b, prefix, err := objstore.OpenBucketEnv(raw, func(k string) string {
		if x := v[k]; x != "" {
			return x
		}
		if strings.HasPrefix(k, "AGENT_KANBAN_S3_") && k != "AGENT_KANBAN_S3_REGION" {
			return "" // only the keys setupValues allowed for this URL
		}
		if v[ambientAWS] != "" && strings.HasPrefix(k, "AWS_") && k != "AWS_REGION" && k != "AWS_DEFAULT_REGION" {
			return "" // a new endpoint doesn't get the server's own credentials
		}
		return os.Getenv(k) // AWS_* and the region aren't board settings
	})
	if err != nil {
		return "", err
	}
	k := prefix + ".agent-kanban-probe"
	if _, err := b.Put(ctx, k, []byte("probe\n"), ""); errors.Is(err, fs.ErrNotExist) {
		return "", errors.New("the bucket doesn't exist")
	} else if err != nil {
		return "", fmt.Errorf("write: %w", err)
	}
	if err := b.Delete(ctx, k); err != nil {
		return "", fmt.Errorf("delete: %w", err)
	}
	return store.Redact(raw), nil
}

// testTurso runs SELECT 1 through the Hrana HTTP API (/v2/pipeline) that Turso Cloud and sqld serve.
// ponytail: a self-hosted "tursodb --sync-server" may not serve it; the real check is the server's first sync.
func testTurso(ctx context.Context, raw, token string) error {
	u := strings.Replace(raw, "libsql://", "https://", 1)
	body := `{"requests":[{"type":"execute","stmt":{"sql":"SELECT 1"}},{"type":"close"}]}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(u, "/")+"/v2/pipeline", strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	if res.StatusCode != http.StatusOK || strings.Contains(string(b), `"type":"error"`) {
		return fmt.Errorf("turso answered %s", res.Status) // not the body: it comes from whatever host was named
	}
	return nil
}
