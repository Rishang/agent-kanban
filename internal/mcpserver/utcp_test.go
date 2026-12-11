package mcpserver

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rishang/agent-kanban/internal/store"
)

// TestMain gives this package its own turso-go library cache. turso-go extracts its library into
// a shared cache without locking, so with a cold cache (fresh CI runner) this package and
// internal/store, run in parallel by go test ./..., can read it half-written ("hash sum mismatch").
// ponytail: per-package cache, ~20 MB extracted per run; drop it once turso-go writes the file atomically.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "turso-go-cache-")
	if err != nil {
		panic(err)
	}
	os.Setenv("TURSO_GO_CACHE_DIR", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func testServer(t *testing.T) *httptest.Server {
	t.Helper()
	dir := t.TempDir()
	d, err := store.Open(filepath.Join(dir, "k.db"), "me", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	p, err := d.AddProject("p", dir)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(Handler(d, func() string { return p.ID }, "test", "http://x"))
	t.Cleanup(ts.Close)
	return ts
}

// do sends a request and returns its status and body; hdr is "Key: value" pairs.
func do(t *testing.T, method, url, body string, hdr ...string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hdr {
		k, v, _ := strings.Cut(h, ": ")
		req.Header.Set(k, v)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return r.StatusCode, string(b)
}

func TestUTCP(t *testing.T) {
	ts := testServer(t)
	code, body := do(t, "GET", ts.URL+"/utcp?agent=bot", "")
	var m struct {
		UTCP  string `json:"utcp_version"`
		Ver   string `json:"manual_version"`
		Tools []struct {
			Name   string
			Inputs struct{ Properties map[string]any }
			Tmpl   map[string]any `json:"tool_call_template"`
		}
	}
	if err := json.Unmarshal([]byte(body), &m); err != nil || code != 200 {
		t.Fatalf("manual = %d %v: %s", code, err, body)
	}
	if m.UTCP == "" || m.Ver != "test" || len(m.Tools) < 10 {
		t.Fatalf("manual: %+v", m)
	}
	ct := m.Tools[0]
	if ct.Tmpl["url"] != "http://x/utcp/"+ct.Name+"?agent=bot" || ct.Tmpl["body_field"] != "body" || ct.Inputs.Properties["body"] == nil {
		t.Errorf("tool %s: %+v %+v", ct.Name, ct.Tmpl, ct.Inputs)
	}
	if code, _ := do(t, "GET", ts.URL+"/utcp?agent=evil", "", "Sec-Fetch-Site: cross-site"); code != http.StatusForbidden {
		t.Errorf("cross-site manual GET = %d, want 403 (it would add agent evil as a member)", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/mcp?agent=evil", "", "Sec-Fetch-Site: cross-site"); code != http.StatusForbidden {
		t.Errorf("cross-site /mcp GET = %d, want 403", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/utcp?agent=bot", "", "Sec-Fetch-Site: same-origin"); code != 200 {
		t.Errorf("same-origin manual GET = %d, want 200", code)
	}
	if strings.Contains(fmt.Sprint(ct.Tmpl), "auth") {
		t.Errorf("no token set, but the manual declares auth: %v", ct.Tmpl)
	}

	call := func(tool, body string, hdr ...string) (int, string) {
		return do(t, "POST", ts.URL+"/utcp/"+tool+"?agent=bot", body, hdr...)
	}
	if code, out := call("create_task", `{"title":"via utcp"}`, "Content-Type: application/json"); code != 200 || !strings.Contains(out, "via utcp") {
		t.Errorf("create_task = %d %s", code, out)
	}
	// UTCP clients send a call without arguments with no body and no Content-Type
	if code, out := call("list_tasks", ""); code != 200 || !strings.Contains(out, "via utcp") {
		t.Errorf("list_tasks without a body = %d %s", code, out)
	}
	if code, out := do(t, "POST", ts.URL+"/utcp/create_task?agent=bot&title=flat", ""); code != 400 || !strings.Contains(out, `under "body"`) {
		t.Errorf("flat arguments = %d %s, want 400 with a hint", code, out)
	}
	if code, _ := call("create_task", `{"title":"csrf"}`, "Sec-Fetch-Site: cross-site"); code != http.StatusForbidden {
		t.Errorf("cross-site post = %d, want 403", code)
	}
	if code, _ := call("nope", `{}`); code != 400 {
		t.Errorf("unknown tool = %d, want 400", code)
	}
	if code, _ := call("get_task", `{"id":"KB-999"}`); code != 400 {
		t.Errorf("tool error = %d, want 400", code)
	}
}

func TestToken(t *testing.T) {
	t.Setenv("AGENT_KANBAN_TOKEN", "s3cret")
	ts := testServer(t)

	for _, bad := range []string{"", "Bearer nope", "s3cret", "Basic s3cret"} {
		if code, _ := do(t, "GET", ts.URL+"/utcp", "", "Authorization: "+bad); code != http.StatusUnauthorized {
			t.Errorf("auth %q = %d, want 401", bad, code)
		}
	}
	for _, ok := range []string{"Bearer s3cret", "bearer s3cret", "  Bearer  s3cret "} {
		if code, _ := do(t, "GET", ts.URL+"/utcp", "", "Authorization: "+ok); code != 200 {
			t.Errorf("auth %q = %d, want 200", ok, code)
		}
	}
	_, body := do(t, "GET", ts.URL+"/utcp", "", "Authorization: Bearer s3cret")
	if !strings.Contains(body, `"api_key":"Bearer ${TOKEN}"`) || strings.Contains(body, "s3cret") {
		t.Errorf("manual must declare ${TOKEN} auth and never leak the token")
	}
	if code, _ := do(t, "POST", ts.URL+"/utcp/list_tasks", `{}`); code != http.StatusUnauthorized {
		t.Errorf("call without token = %d, want 401", code)
	}

	// /mcp is behind the same token
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	mcpHdr := []string{"Content-Type: application/json", "Accept: application/json, text/event-stream"}
	if code, _ := do(t, "POST", ts.URL+"/mcp", list, mcpHdr...); code != http.StatusUnauthorized {
		t.Errorf("/mcp without token = %d, want 401", code)
	}
	if code, _ := do(t, "POST", ts.URL+"/mcp", list, append(mcpHdr, "Authorization: Bearer s3cret")...); code != 200 {
		t.Errorf("/mcp with token = %d, want 200", code)
	}
}
