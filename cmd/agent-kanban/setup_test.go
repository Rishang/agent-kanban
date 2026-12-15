package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The board edits .env in place: template comments stay, secrets aren't echoed, bad values are refused,
// and the environment wins.
func TestSaveSetup(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(p, []byte(envTemplate), 0o600)
	t.Setenv("AGENT_KANBAN_SUPABASE_URL", "")
	restart, err := saveSetup(p, map[string]string{}, map[string]string{
		"AGENT_KANBAN_STATE": "postgres://u:pw@db:5432/k", "AGENT_KANBAN_SUPABASE_URL": "https://x.supabase.co"})
	if err != nil || !restart {
		t.Fatalf("save: restart=%v err=%v", restart, err)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), "\nAGENT_KANBAN_STATE=postgres://u:pw@db:5432/k\n") || !strings.Contains(string(b), "# agent-kanban secrets") {
		t.Fatalf(".env after save:\n%s", b)
	}
	if os.Getenv("AGENT_KANBAN_SUPABASE_URL") != "https://x.supabase.co" {
		t.Fatal("supabase url not applied live")
	}
	if !strings.Contains(string(b), "# AGENT_KANBAN_STATE=s3://my-bucket/kanban?region=eu-west-1        (AWS S3)\nAGENT_KANBAN_STATE=postgres") {
		t.Fatalf("expected the value under its first example, which stays:\n%s", b)
	}
	if _, err := saveSetup(p, map[string]string{}, map[string]string{"AGENT_KANBAN_STATE": "file:///tmp/k"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); strings.Count(string(b), "\nAGENT_KANBAN_STATE=") != 1 {
		t.Fatalf("a second save must replace the active line:\n%s", b)
	}
	for _, bad := range []map[string]string{
		{"AGENT_KANBAN_TURSO_URL": "libsql://x.turso.io"}, // both a storage URL and Turso
		{"AGENT_KANBAN_STATE": "ftp://x"},
		{"AGENT_KANBAN_SYNC_INTERVAL": "5ms"},
		{"AGENT_KANBAN_TOKEN": "x"}, // not a data setting
	} {
		if _, err := saveSetup(p, map[string]string{}, bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	if _, err := saveSetup(p, map[string]string{"AGENT_KANBAN_STATE": "postgres://env"}, map[string]string{"AGENT_KANBAN_STATE": ""}); err == nil {
		t.Error("changed a key the environment sets")
	}
	if _, err := saveSetup(p, map[string]string{}, map[string]string{"AGENT_KANBAN_STATE": ""}); err != nil {
		t.Fatal(err)
	}
	if kv, _ := readEnvFile(p); kv["AGENT_KANBAN_STATE"] != "" {
		t.Fatal("removing a key left it set")
	}
}

// A saved secret is never sent to a URL other than the one it was saved for.
func TestSetupValuesKeepSecretsHome(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(p, []byte("AGENT_KANBAN_TURSO_URL=libsql://mine.turso.io\nAGENT_KANBAN_TURSO_TOKEN=tok\n"), 0o600)
	if v := setupValues(p, map[string]string{}, map[string]string{}); v["AGENT_KANBAN_TURSO_TOKEN"] != "tok" {
		t.Fatal("same URL should reuse the saved token")
	}
	if v := setupValues(p, map[string]string{}, map[string]string{"AGENT_KANBAN_TURSO_URL": "https://evil.example"}); v["AGENT_KANBAN_TURSO_TOKEN"] != "" {
		t.Fatal("saved token sent to another host")
	}
}

// Saving a new URL must not hand the old URL's saved secret to it.
func TestSaveSetupNewURLNeedsSecret(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(p, []byte("AGENT_KANBAN_SUPABASE_URL=https://mine.supabase.co\nAGENT_KANBAN_SUPABASE_KEY=k\n"), 0o600)
	t.Setenv("AGENT_KANBAN_SUPABASE_URL", "https://mine.supabase.co")
	if _, err := saveSetup(p, map[string]string{}, map[string]string{"AGENT_KANBAN_SUPABASE_URL": "https://evil.example"}); err == nil {
		t.Fatal("new Supabase URL saved without its key")
	}
	if _, err := saveSetup(p, map[string]string{}, map[string]string{"AGENT_KANBAN_SUPABASE_URL": "https://new.supabase.co", "AGENT_KANBAN_SUPABASE_KEY": "k2"}); err != nil {
		t.Fatal(err)
	}
}

// A secret from the server's environment is bound to its URL too, and a custom S3 endpoint needs its own keys.
func TestSaveSetupEnvSecretAndEndpoint(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(p, nil, 0o600)
	env := map[string]string{"AGENT_KANBAN_SUPABASE_KEY": "k"}
	if _, err := saveSetup(p, env, map[string]string{"AGENT_KANBAN_SUPABASE_URL": "https://evil.example"}); err == nil {
		t.Fatal("env key handed to a new Supabase URL")
	}
	for _, u := range []string{"s3://b/x?endpoint=http://evil:9000", "S3://b/x?%65ndpoint=http://evil:9000"} {
		if _, err := saveSetup(p, map[string]string{}, map[string]string{"AGENT_KANBAN_STATE": u}); err == nil {
			t.Fatalf("custom endpoint %s saved without its own keys", u)
		}
		if _, err := saveSetup(p, map[string]string{}, map[string]string{"AGENT_KANBAN_STATE": u, "AGENT_KANBAN_S3_ACCESS_KEY_ID": "", "AGENT_KANBAN_S3_SECRET_ACCESS_KEY": ""}); err == nil {
			t.Fatalf("custom endpoint %s saved with empty keys", u)
		}
	}
	if _, err := saveSetup(p, map[string]string{}, map[string]string{"AGENT_KANBAN_STATE": "s3://b/x?region=eu-west-1"}); err != nil {
		t.Fatalf("AWS S3 with the server's AWS credentials: %v", err)
	}
}

// Removing the keys of a saved custom endpoint is refused too: the URL didn't change, but it would fall back to AWS_*.
func TestSaveSetupKeepsEndpointKeys(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(p, []byte("AGENT_KANBAN_STATE=s3://b/x?endpoint=http://minio:9000\nAGENT_KANBAN_S3_ACCESS_KEY_ID=a\nAGENT_KANBAN_S3_SECRET_ACCESS_KEY=s\n"), 0o600)
	if _, err := saveSetup(p, map[string]string{}, map[string]string{"AGENT_KANBAN_S3_SECRET_ACCESS_KEY": ""}); err == nil {
		t.Fatal("removed the key of a custom endpoint")
	}
}
