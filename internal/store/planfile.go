package store

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Plan files. A plan sent as a path is read from the project's folder. With the project setting
// storage = "files" the task stays linked to that file (tasks.plan_path): edits in the repo come back
// as new versions (RefreshPlans), and board edits and status changes are written to the file, so a spec kept
// in git shows what was approved. The database copy stays either way, for sync and export.

// StorageFiles is the storage setting that keeps plans (synced both ways) and open tickets (exported one way) as files in the repo.
const StorageFiles = "files"

// PlanDir is the repo folder for plan files.
const PlanDir = ".agent-kanban/plans"

var (
	cssLinkRe = regexp.MustCompile(`<link rel="stylesheet" href="_assets/plan\.css">\n?`)
	jsLinkRe  = regexp.MustCompile(`<script src="_assets/plan\.js"( defer)?></script>\n?`)
	backRe    = regexp.MustCompile(`\s*<a class="back" href="index\.html">[^<]*</a>`)
	// frontKeys are the front matter keys the board owns, each matching its line (with its newline, for removal).
	frontKeys = map[string]*regexp.Regexp{
		"status": regexp.MustCompile(`(?m)^status:.*(?:\n|$)`),
		"story":  regexp.MustCompile(`(?m)^story:.*(?:\n|$)`),
	}
	mdxHeadRe = regexp.MustCompile(`\A(?:[ \t]*(?:import|export)\s[^\n]*\n|[ \t]*\n)*`) // leading MDX import/export lines
)

// planFile resolves path (relative to dir, or absolute) to a file inside dir and returns it with its
// path relative to dir. Symlinks may not lead outside. The file need not exist yet.
func planFile(dir, path string) (abs, rel string, err error) {
	if dir == "" {
		return "", "", errors.New("this project has no folder on disk; send the plan as body instead")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	outside := fmt.Errorf("path must be inside the project folder %s", dir)
	inside := func(root, p string) bool {
		r, err := filepath.Rel(root, p)
		return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
	}
	if !inside(dir, path) { // as written, then again with symlinks resolved
		return "", "", outside
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", "", err
	}
	// Resolve the nearest existing ancestor (the file itself if it exists), so a symlinked folder on the
	// way can't lead outside; the parts that don't exist yet are joined back unresolved.
	existing, rest := path, ""
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return "", "", outside
		}
		rest, existing = filepath.Join(filepath.Base(existing), rest), parent
	}
	resolved, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", "", err
	}
	real := filepath.Join(resolved, rest)
	if !inside(root, real) {
		return "", "", outside
	}
	rel, _ = filepath.Rel(root, real)
	return real, filepath.ToSlash(rel), nil
}

func planExt(path string) bool { return mdPlan(path) || isHTMLFile(path) }

func mdPlan(path string) bool {
	return slices.Contains([]string{".md", ".mdx", ".markdown"}, strings.ToLower(filepath.Ext(path)))
}

func isHTMLFile(path string) bool { return strings.EqualFold(filepath.Ext(path), ".html") }

// ReadPlanFile reads a plan file inside dir. An html-plan-report page gets its _assets inlined (bundle_plan.py).
func ReadPlanFile(dir, path string) (content, rel string, err error) {
	if !planExt(path) {
		return "", "", errors.New("path must be a .md, .mdx or .html file")
	}
	abs, rel, err := planFile(dir, path)
	if err != nil {
		return "", "", err
	}
	f, err := os.Open(abs)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxPlan+1))
	if err != nil || !isHTMLFile(abs) {
		return string(b), rel, err
	}
	page, err := bundlePlan(string(b), dir, filepath.Dir(abs))
	return page, rel, err
}

// bundlePlan makes an html-plan-report page standalone, like the skill's bundle_plan.py:
// it inlines _assets/plan.css and plan.js from beside the page (pageDir; both must resolve inside the project
// folder root, like the page) and drops the "← All plans" link.
func bundlePlan(page, root, pageDir string) (string, error) {
	if !cssLinkRe.MatchString(page) && !jsLinkRe.MatchString(page) {
		return page, nil // already standalone
	}
	asset := func(name string) (string, error) {
		abs, _, err := planFile(root, filepath.Join(pageDir, "_assets", name))
		if err != nil {
			return "", err
		}
		b, err := os.ReadFile(abs)
		if err != nil {
			return "", fmt.Errorf("%w (run the skill's update_index.py, or bundle_plan.py, first)", err)
		}
		return string(b), nil
	}
	css, err := asset("plan.css")
	if err != nil {
		return "", err
	}
	js, err := asset("plan.js")
	if err != nil {
		return "", err
	}
	page = cssLinkRe.ReplaceAllLiteralString(page, "<style>\n"+css+"</style>\n")
	page = jsLinkRe.ReplaceAllLiteralString(page, "<script>\n"+js+"</script>\n")
	page = backRe.ReplaceAllString(page, "")
	return strings.Replace(page, "<head>", "<head>\n<meta name=\"plan-bundle\" content=\"standalone\">", 1), nil
}

// renderPlanFile is the file for a markdown plan: the old file's front matter (status: set) and MDX
// import/export lines, then body. A file without front matter gets one holding the status.
func renderPlanFile(old, body, status string) string {
	front, rest := "", old
	if m := frontRe.FindString(old); m != "" {
		front, rest = m, old[len(m):]
	}
	front = setFront(front, "status", status)
	head := strings.TrimSpace(mdxHeadRe.FindString(rest))
	if head != "" {
		head += "\n"
	}
	return front + head + "\n" + body + "\n"
}

// setFront sets key: value in the file's front matter (adding one if needed) and leaves everything else.
// An empty value removes the key.
func setFront(old, key, value string) string {
	line := frontKeys[key]
	m := frontRe.FindStringSubmatch(old)
	if m == nil {
		if value == "" {
			return old
		}
		return "---\n" + key + ": " + value + "\n---\n" + old
	}
	inner := ""
	if strings.TrimSpace(m[1]) != "" {
		inner = strings.TrimRight(m[1], "\n") + "\n"
	}
	switch {
	case value == "": // only that line goes; the rest of the front matter stays as written
		inner = line.ReplaceAllLiteralString(inner, "")
	case line.MatchString(inner):
		inner = line.ReplaceAllLiteralString(inner, key+": "+value+"\n")
	default:
		inner += key + ": " + value + "\n"
	}
	if inner == "" {
		return old[len(m[0]):]
	}
	return "---\n" + inner + "---\n" + old[len(m[0]):]
}

// mdTarget resolves a linked markdown plan file for writing: inside dir, a regular file (or not there yet).
func mdTarget(dir, rel string) (string, error) {
	if filepath.IsAbs(rel) || !mdPlan(rel) { // plan_path can arrive by sync: only ever write markdown plan files
		return "", fmt.Errorf("%s is not a markdown plan file", rel)
	}
	abs, _, err := planFile(dir, rel)
	if err != nil {
		return "", err
	}
	// planFile resolves symlinks: refuse a linked plan path that is a symlink, or resolves to a non-markdown file.
	if fi, err := os.Lstat(filepath.Join(dir, rel)); (err == nil && fi.Mode()&os.ModeSymlink != 0) || !mdPlan(abs) {
		return "", fmt.Errorf("%s is a symlink or not a markdown plan file; plan files must be regular files", rel)
	}
	return abs, nil
}

// writePlanFile updates a linked markdown plan file; HTML pages are only read, never rewritten. The front matter
// gets the plan's status and story (the board's: a file edit changes neither).
// statusOnly changes just the front matter, leaving the rest of the file as it is on disk.
func writePlanFile(dir, rel, body, status, story string, statusOnly bool) error {
	if IsHTMLPlan(body) {
		return nil
	}
	abs, err := mdTarget(dir, rel)
	if err != nil {
		return err
	}
	old, err := os.ReadFile(abs)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	next := renderPlanFile(string(old), body, status)
	if statusOnly && len(old) > 0 {
		next = setFront(string(old), "status", status)
	}
	if story != "" { // without one, reconcile (setPlanFileStory) drops a line the board wrote
		next = setFront(next, "story", story)
	}
	if next == string(old) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	return writeFileAtomic(abs, []byte(next))
}

// planFileUndo runs write, which writes the plan file rel, and returns how to put the file back as it was. The undo
// does nothing if the file changed again since.
func planFileUndo(dir, rel string, write func()) (undo func()) {
	abs, err := mdTarget(dir, rel)
	if err != nil { // an HTML page (never rewritten), or a path write refuses
		write()
		return func() {}
	}
	old, oldErr := os.ReadFile(abs)
	write()
	wrote, err := os.ReadFile(abs)
	if err != nil {
		return func() {}
	}
	return func() {
		if cur, err := os.ReadFile(abs); err != nil || !bytes.Equal(cur, wrote) {
			return
		}
		if oldErr != nil {
			os.Remove(abs)
		} else if err := writeFileAtomic(abs, old); err != nil {
			log.Printf("plan file %s: not put back after a failed save: %v", rel, err)
		}
	}
}

// setPlanFileStory puts the board's story in a linked markdown plan file's front matter, touching nothing else:
// the story is set on the board, so a hand edit of it is put back. Without a story, only a line naming a board id
// (one of the project's id prefixes) goes: a linked document may have a story: of its own, such as another
// tracker's. A missing file is left missing.
func setPlanFileStory(dir, rel, story string, prefixes map[string]bool) error {
	abs, err := mdTarget(dir, rel)
	if err != nil {
		return err
	}
	old, err := os.ReadFile(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if story == "" {
		m := frontRe.FindStringSubmatch(string(old))
		if m == nil {
			return nil
		}
		_, v, _ := strings.Cut(frontKeys["story"].FindString(m[1]), ":")
		if !prefixes[idPrefix(strings.Trim(strings.TrimSpace(v), `"'`))] {
			return nil
		}
	}
	if next := setFront(string(old), "story", story); next != string(old) {
		return writeFileAtomic(abs, []byte(next))
	}
	return nil
}

// idPrefix is the prefix of a board id: KB for KB-12, "" for anything else.
func idPrefix(id string) string {
	i := strings.LastIndex(id, "-") // an imported board's prefix can hold a dash
	if i < 0 {
		return ""
	}
	if _, err := strconv.ParseUint(id[i+1:], 10, 64); err != nil {
		return ""
	}
	return id[:i]
}

// newPlanPath is where a plan created on the board goes in files mode: PlanDir/<id>-<title>.mdx.
func newPlanPath(t Task) string {
	slug := slugRe.ReplaceAllString(strings.ToLower(t.Title), "-")
	slug = cmp.Or(strings.Trim(slug[:min(len(slug), 48)], "-"), "plan")
	return PlanDir + "/" + strings.ToLower(t.ID) + "-" + slug + ".mdx"
}
