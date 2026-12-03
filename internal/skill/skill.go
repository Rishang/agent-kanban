// Package skill syncs the agent skills that teach the board workflow and plan writing.
//
// The skill text is not compiled into the binary. It is fetched from the repository so a
// skill edit reaches users without a release.
package skill

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DefaultURL is the skill on the repository's main branch.
const DefaultURL = "https://raw.githubusercontent.com/Rishang/agent-kanban/main/skills/kanban/SKILL.md"

// kanbanFile is the board-workflow skill, the file DefaultURL names. It is the only required one.
const kanbanFile = "kanban/SKILL.md"

// extras are the other skill files, fetched from the same folder as kanbanFile when the URL ends in it.
// ponytail: a fixed list, so a new reference file needs a release before `skill sync` installs it;
// read a manifest from the repo if that starts to hurt.
var extras = []string{
	"kanban-plan/SKILL.md",
	"kanban-plan/diagrams.md",
	"kanban-plan/system-design.md",
	"kanban-plan/revising.md",
	"kanban-plan/html-plans.md",
}

// File is one skill file: its path under a skills root, and its content.
type File struct {
	Rel  string
	Body []byte
}

// FetchAll downloads the kanban skill from rawURL and, when rawURL ends in kanban/SKILL.md, the
// kanban-plan skill next to it. Only the kanban skill is required: an extra that fails (a pinned
// older tag, a mirror with one file) is returned in skipped, and its skill is left out whole.
func FetchAll(ctx context.Context, rawURL string) (files []File, skipped []error, err error) {
	body, err := Fetch(ctx, rawURL)
	if err != nil {
		return nil, nil, err
	}
	files = []File{{kanbanFile, body}}
	base, ok := strings.CutSuffix(rawURL, kanbanFile)
	if !ok {
		return files, nil, nil
	}
	var plan []File
	for _, rel := range extras {
		b, err := fetch(ctx, base+rel, strings.HasSuffix(rel, "SKILL.md"))
		if err != nil {
			return files, []error{fmt.Errorf("kanban-plan skill not installed: %w", err)}, nil
		}
		plan = append(plan, File{rel, b})
	}
	return append(files, plan...), nil, nil
}

const maxSize = 256 << 10 // a skill is a short markdown file; refuse anything bigger

// Fetch downloads the skill from rawURL. Only https is accepted, except plain http to a
// loopback host so tests and local mirrors work.
func Fetch(ctx context.Context, rawURL string) ([]byte, error) { return fetch(ctx, rawURL, true) }

// fetch is Fetch; frontMatter is false for a skill's reference files, which are plain markdown.
func fetch(ctx context.Context, rawURL string, frontMatter bool) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("bad skill URL: %w", err)
	}
	if err := checkScheme(u); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	// Redirects get the same scheme check, so an https URL cannot bounce to plain http.
	client := &http.Client{CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		return checkScheme(r.URL)
	}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch skill: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch skill: %s returned %s", rawURL, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	if err != nil {
		return nil, fmt.Errorf("fetch skill: %w", err)
	}
	if len(body) > maxSize {
		return nil, fmt.Errorf("fetch skill: response is larger than %d bytes", maxSize)
	}
	// A skill starts with YAML front matter; this catches HTML error pages and proxies.
	if frontMatter && !bytes.HasPrefix(body, []byte("---\n")) && !bytes.HasPrefix(body, []byte("---\r\n")) {
		return nil, fmt.Errorf("fetch skill: %s is not a SKILL.md (no front matter)", rawURL)
	}
	if !frontMatter && bytes.HasPrefix(bytes.TrimSpace(body), []byte("<")) { // an HTML error page, not markdown
		return nil, fmt.Errorf("fetch skill: %s is not markdown", rawURL)
	}
	return body, nil
}

func checkScheme(u *url.URL) error {
	if u.Scheme == "https" || (u.Scheme == "http" && isLoopback(u.Hostname())) {
		return nil
	}
	return fmt.Errorf("skill URL must be https: %s", u)
}

func isLoopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// Install writes each file to <root>/<Rel> for each root and returns the written paths.
func Install(files []File, roots ...string) ([]string, error) {
	var out []string
	for _, r := range roots {
		for _, f := range files {
			p := filepath.Join(r, filepath.FromSlash(f.Rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return out, err
			}
			if err := os.WriteFile(p, f.Body, 0o644); err != nil {
				return out, err
			}
			out = append(out, p)
		}
	}
	return out, nil
}
