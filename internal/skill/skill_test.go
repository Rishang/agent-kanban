package skill

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func serve(t *testing.T, status int, body string) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func redirect(t *testing.T, to string) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, to, http.StatusFound)
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func TestFetch(t *testing.T) {
	const good = "---\nname: kanban\n---\n# hi\n"
	got, err := Fetch(context.Background(), serve(t, 200, good))
	if err != nil || string(got) != good {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestFetchFollowsSafeRedirect(t *testing.T) {
	const good = "---\nname: kanban\n---\n"
	got, err := Fetch(context.Background(), redirect(t, serve(t, 200, good)))
	if err != nil || string(got) != good {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestFetchRejects(t *testing.T) {
	cases := map[string]string{
		"not found":        serve(t, 404, "nope"),
		"html page":        serve(t, 200, "<html>captive portal</html>"),
		"too big":          serve(t, 200, "---\n"+strings.Repeat("x", maxSize)),
		"plain http":       "http://example.com/SKILL.md",
		"ftp scheme":       "ftp://example.com/SKILL.md",
		"redirect to http": redirect(t, "http://example.com/SKILL.md"),
	}
	for name, u := range cases {
		if _, err := Fetch(context.Background(), u); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestInstall(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	paths, err := Install([]File{{"kanban/SKILL.md", []byte("---\nx\n")}, {"kanban-plan/diagrams.md", []byte("# d\n")}}, a, b)
	if err != nil || len(paths) != 4 {
		t.Fatalf("paths=%v err=%v", paths, err)
	}
	if got, _ := os.ReadFile(filepath.Join(a, "kanban", "SKILL.md")); string(got) != "---\nx\n" {
		t.Fatalf("content %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(b, "kanban-plan", "diagrams.md")); string(got) != "# d\n" {
		t.Fatalf("content %q", got)
	}
}

// tree serves a skills folder; missing paths are 404.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s.URL + "/"
}

func TestFetchAll(t *testing.T) {
	all := map[string]string{kanbanFile: "---\nname: kanban\n---\n"}
	for _, rel := range extras {
		all[rel] = "---\nname: kanban-plan\n---\n" // front matter is only required of SKILL.md
	}
	all["kanban-plan/diagrams.md"] = "# Diagrams\n"
	files, skipped, err := FetchAll(context.Background(), tree(t, all)+kanbanFile)
	if err != nil || len(skipped) != 0 || len(files) != 1+len(extras) {
		t.Fatalf("files=%d skipped=%v err=%v", len(files), skipped, err)
	}

	// a pinned tag from before kanban-plan grew a file: the kanban skill installs, kanban-plan is left out whole
	delete(all, "kanban-plan/revising.md")
	files, skipped, err = FetchAll(context.Background(), tree(t, all)+kanbanFile)
	if err != nil || len(skipped) != 1 || len(files) != 1 || files[0].Rel != kanbanFile {
		t.Fatalf("files=%v skipped=%v err=%v", files, skipped, err)
	}

	// a mirror URL that isn't .../kanban/SKILL.md: just that one file, as before
	files, skipped, err = FetchAll(context.Background(), serve(t, 200, "---\nname: kanban\n---\n"))
	if err != nil || len(skipped) != 0 || len(files) != 1 {
		t.Fatalf("files=%v skipped=%v err=%v", files, skipped, err)
	}

	// an HTML page where a reference file should be is not installed
	all["kanban-plan/revising.md"] = "<html>captive portal</html>"
	if _, skipped, _ = FetchAll(context.Background(), tree(t, all)+kanbanFile); len(skipped) != 1 {
		t.Fatalf("html reference file accepted: %v", skipped)
	}
}

// TestSkillFiles checks the skills in the repo the way `skill sync` and an agent will meet them:
// every file is on the sync list, front matter is loadable, and links between files resolve.
// ponytail: structure only. Whether a description triggers on the right requests needs a model
// in the loop (the skill-creator evals); nothing here measures that.
func TestSkillFiles(t *testing.T) {
	root := filepath.Join("..", "..", "skills")
	var onDisk []string
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			onDisk = append(onDisk, filepath.ToSlash(rel))
		}
		return err
	})
	synced := append([]string{kanbanFile}, extras...)
	slices.Sort(onDisk)
	slices.Sort(synced)
	if !slices.Equal(onDisk, synced) {
		t.Errorf("skills/ and the sync list differ (add the file to extras, or delete it):\n on disk: %v\n synced:  %v", onDisk, synced)
	}

	linkRe := regexp.MustCompile(`\]\(([\w.-]+\.md)\)`)
	fieldRe := func(k string) *regexp.Regexp { return regexp.MustCompile(`(?m)^` + k + `: (.+)$`) }
	for _, rel := range onDisk {
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		if len(b) > maxSize {
			t.Errorf("%s: %d bytes, over the %d that Fetch accepts", rel, len(b), maxSize)
		}
		for _, m := range linkRe.FindAllStringSubmatch(string(b), -1) {
			if _, err := os.Stat(filepath.Join(root, filepath.Dir(rel), m[1])); err != nil {
				t.Errorf("%s links to %s, which is not in its folder", rel, m[1])
			}
		}
		if filepath.Base(rel) != "SKILL.md" {
			continue
		}
		head, _, ok := strings.Cut(strings.TrimPrefix(string(b), "---\n"), "\n---\n")
		if !ok || !strings.HasPrefix(string(b), "---\n") {
			t.Errorf("%s: no front matter", rel)
			continue
		}
		if m := fieldRe("name").FindStringSubmatch(head); m == nil || m[1] != filepath.Dir(rel) {
			t.Errorf("%s: name %v should be its folder %q", rel, m, filepath.Dir(rel))
		}
		// agents load skills by description; the Agent Skills format caps it at 1024 characters
		if m := fieldRe("description").FindStringSubmatch(head); m == nil || len(m[1]) > 1024 {
			t.Errorf("%s: description missing or over 1024 characters", rel)
		}
	}
}
