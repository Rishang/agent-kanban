package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Rishang/agent-kanban/internal/api"
	"github.com/Rishang/agent-kanban/internal/store"
)

// watch prints one line per comment that @mentions the agent, from the running server's event stream.
// A harness turns each line into a turn: Claude Code's Monitor tool, a pi extension, an opencode plugin.
// After a reconnect it catches up on mentions made while it was away, from the boards' comments.
func watch(args []string) error {
	addr := "127.0.0.1:7777"
	if dir, err := configDir(); err == nil {
		loadEnvFile(filepath.Join(dir, ".env")) // AGENT_KANBAN_ADDR may live there, as for serve
		if st, err := loadSettings(dir); err == nil && st.Addr != "" {
			addr = st.Addr
		}
	}
	fs := flag.NewFlagSet("watch", flag.ExitOnError)
	agent := fs.String("agent", "", "agent name to watch @mentions for (required); @agent also matches")
	project := fs.String("project", "", "only this project id (default: the project registered for this folder, else all)")
	tasks := fs.String("task", "", "only these tasks, comma-separated, e.g. KB-12,15 (default: all), so parallel sessions each get their own")
	fs.StringVar(&addr, "addr", envOr("AGENT_KANBAN_ADDR", addr), "server address")
	fs.Parse(args)
	name := strings.ToLower(*agent)
	if !store.NameRe.MatchString(name) {
		return fmt.Errorf("--agent: need a name like claude")
	}
	w := watcher{base: "http://" + addr, name: name, project: *project, mention: mentionRe(name), only: map[string]bool{}, printed: map[int64]bool{},
		seen: map[string]map[int64]bool{}}
	if w.project == "" {
		w.home, _ = currentProject() // looked up on each connect and whenever the project list changes
	}
	for _, t := range strings.Split(*tasks, ",") {
		if t = taskNum(strings.TrimSpace(t)); t != "" {
			w.only[t] = true
		}
	}
	wait := time.Second
	for {
		start := time.Now()
		err := w.follow()
		if time.Since(start) > time.Minute {
			wait = time.Second // it was up: this is a new outage
		}
		if wait == time.Second {
			fmt.Fprintln(os.Stderr, "watch: disconnected, retrying:", err) // once per outage, not every attempt
		}
		time.Sleep(wait)
		wait = min(wait*2, 30*time.Second)
	}
}

type watcher struct {
	base, name, project string
	home                string                    // when set, project is the one registered from this folder
	warned              bool                      // said once that home has no project
	seen                map[string]map[int64]bool // project -> comment ids catch-up has looked at (by id, not time: synced comments keep their remote time)
	mention             *regexp.Regexp
	only                map[string]bool // task numbers; empty = all
	printed             map[int64]bool  // comment ids already printed
}

// taskNum reduces KB-12, kb-12 or 12 to "12", so --task accepts the forms the tools do.
func taskNum(id string) string {
	return id[strings.LastIndex(id, "-")+1:]
}

// mentionRe matches @name, or @agent for whichever agent watches the task, as a whole word, any case.
func mentionRe(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:^|[^\w@])@(?:` + regexp.QuoteMeta(name) + `|agent)(?:[^\w-]|$)`)
}

// emit prints a comment once if it is for this agent (callers pass only comments written by people, so agents can't wake each other): one line, with the highlighted passage if any; get_task/get_plan (get_story when the id is a story's) have it all.
func (w *watcher) emit(project, task string, id int64, who, quote, text string) {
	if w.printed[id] || (w.project != "" && project != w.project) ||
		(len(w.only) > 0 && !w.only[taskNum(task)]) || !w.mention.MatchString(text) {
		return
	}
	w.printed[id] = true
	on := ""
	if quote != "" {
		on = fmt.Sprintf(" on %q", clip(quote, 120))
	}
	fmt.Printf("%s #%d (project %s) %s%s: %s\n", task, id, project, who, on, clip(text, 300))
}

// clip flattens whitespace and cuts s at n runes.
func clip(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > n {
		r = append(r[:n], '…')
	}
	return string(r)
}

// follow connects to the event stream, prints the comments it missed, then live ones until the stream ends.
func (w *watcher) follow() error {
	resp, err := http.Get(w.base + "/api/events")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("events: %s", resp.Status)
	}
	if err := w.resolve(); err != nil {
		return err
	}
	w.catchUp()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var m api.Msg
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok || json.Unmarshal([]byte(data), &m) != nil {
			continue
		}
		switch {
		case m.Via == "sync": // comments pulled from another machine arrive without their own events
			w.catchUp()
		case m.Project == "": // the project list changed: this folder may have just been registered
			w.resolve()
		case m.Action == "commented on" && m.Via == "ui": // people comment on the board; agents ("mcp") never wake agents
			for _, task := range append([]string{m.TaskID}, m.AlsoOn...) { // --task may name any task on a shared plan; printed once
				w.emit(m.Project, task, m.CommentID, m.Who, m.Quote, m.Text)
			}
		}
	}
	if sc.Err() != nil {
		return sc.Err()
	}
	return fmt.Errorf("stream closed")
}

// resolve sets project to the one registered from home, if any.
func (w *watcher) resolve() error {
	if w.home == "" {
		return nil
	}
	ps, err := w.projects()
	if err != nil {
		return err
	}
	w.project = ""
	for _, p := range ps {
		if p.Dir == w.home {
			w.project = p.ID
		}
	}
	if w.project == "" && !w.warned {
		fmt.Fprintf(os.Stderr, "watch: no project registered for %s; watching all projects, where --task matches that number in each (run agent-kanban here to register it)\n", w.home)
		w.warned = true
	}
	return nil
}

// catchUp prints matching comments by people that it hasn't looked at yet, from the boards (the stream is live-only).
// The first look at a project only notes its comments: mentions from before the watch started don't fire.
// ponytail: a burst of 64+ events can still drop a live one (the server's per-subscriber buffer); the next catch-up finds it.
// ponytail: seen grows with the comment count; fine for a board.
func (w *watcher) catchUp() {
	ps := []store.Project{{ID: w.project}}
	var err error
	if w.project == "" {
		ps, err = w.projects()
	}
	for i := 0; err == nil && i < len(ps); i++ {
		pid := ps[i].ID
		var b store.Board
		if err = getJSON(w.base+"/api/p/"+pid+"/board", &b); err != nil {
			break
		}
		agents := map[string]bool{}
		for _, m := range b.Members {
			agents[m.Name] = m.Agent
		}
		seen, old := w.seen[pid]
		if !old {
			seen = map[int64]bool{}
			w.seen[pid] = seen
		}
		var looked []int64                                 // marked as seen after the loop: a shared plan's comments are on each of its tasks, and --task may want a later one
		emitNew := func(item string, cs []store.Comment) { // item: a task or a story
			for _, c := range cs {
				if !seen[c.ID] && old && !agents[c.Who] {
					w.emit(pid, item, c.ID, c.Who, c.Quote, c.Text)
				}
				looked = append(looked, c.ID)
			}
		}
		for _, t := range b.Tasks {
			emitNew(t.ID, t.Comments)
		}
		for _, st := range b.Stories { // stories take ids from the tasks' counter: --task 9 matches story KBS-9 too
			emitNew(st.ID, st.Comments)
		}
		for _, id := range looked {
			seen[id] = true
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "watch: catch-up:", err)
	}
}

func (w *watcher) projects() ([]store.Project, error) {
	var r struct{ Projects []store.Project }
	err := getJSON(w.base+"/api/projects", &r)
	return r.Projects, err
}

func getJSON(url string, v any) error {
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}
