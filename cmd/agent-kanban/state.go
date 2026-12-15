// `agent-kanban state`: moves a whole board between storage backends as canonical JSON (internal/store/state.go).
// A side is a SQLite file path or a storage URL (s3://…, file:///…, postgres://…). By default it is the board that `serve`
// would open (Turso included), so `state export > backup.json` just works. Stop the server first: it holds the file.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Rishang/agent-kanban/internal/store"
)

const stateUsage = `Usage:
  agent-kanban state export  [--from SIDE] > board.json
  agent-kanban state import  [--to SIDE] board.json      (replaces the projects in the file; others stay)
  agent-kanban state migrate --from SIDE --to SIDE

SIDE is a SQLite file (e.g. ~/.config/agent-kanban/kanban.db) or a storage URL:
  s3://bucket/prefix?region=…&endpoint=…   file:///path   postgres://user:pass@host/db
Default: the board the server uses (AGENT_KANBAN_STATE / AGENT_KANBAN_TURSO_URL, else kanban.db).
Import into object storage is refused while another process holds its lock.
Import replaces the projects in the file; migrate refuses a project the target already has.
Members are merged, and comment/event ids move past the target's when they would clash.
`

func stateCmd(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, stateUsage)
		return nil
	}
	dir, err := configDir()
	if err != nil {
		return err
	}
	if err := loadEnvFile(filepath.Join(dir, ".env")); err != nil {
		return err
	}
	st, err := loadSettings(dir)
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("state "+args[0], flag.ExitOnError)
	from := fs.String("from", "", "source: SQLite file or storage URL")
	to := fs.String("to", "", "target: SQLite file or storage URL")
	fs.Parse(args[1:])
	me := st.User
	if me == "" {
		me = currentUser()
	}
	// open opens one side. A source is opened read-only: export changes nothing, takes no storage lock and
	// adds no members. A source file must exist: a typo would otherwise create an empty board.
	open := func(side string, source bool) (*store.DB, error) {
		opener := store.Open
		if source {
			opener = store.OpenSource
		}
		if side == "" {
			sc, err := syncConfig(st)
			if err != nil {
				return nil, err
			}
			return opener(envOr("AGENT_KANBAN_DB", filepath.Join(dir, "kanban.db")), me, sc)
		}
		if !strings.Contains(side, "://") {
			if _, err := os.Stat(side); source && err != nil {
				return nil, fmt.Errorf("source %w", err)
			}
			return opener(side, me, nil)
		}
		if store.KeepsLocalReplica(side) {
			// A Turso side would turn kanban.db itself into its replica. Turso boards are the default side
			// when AGENT_KANBAN_TURSO_URL is set, where kanban.db already is that replica.
			return nil, fmt.Errorf("%s: for Turso, set AGENT_KANBAN_TURSO_URL and leave the side out", side)
		}
		// these adapters keep nothing on disk; the path is only what Open's signature asks for
		return opener(filepath.Join(dir, "kanban.db"), me, &store.SyncConfig{URL: side, Interval: 30 * time.Second})
	}

	switch args[0] {
	case "export":
		d, err := open(*from, true)
		if err != nil {
			return err
		}
		defer d.Close()
		docs, err := d.ExportState()
		if err != nil {
			return err
		}
		out, err := store.MarshalState(docs)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(append(out, '\n'))
		return err
	case "import":
		if fs.NArg() != 1 {
			return errors.New("state import needs one file (- for stdin)")
		}
		var data []byte
		if fs.Arg(0) == "-" {
			data, err = io.ReadAll(os.Stdin)
		} else {
			data, err = os.ReadFile(fs.Arg(0))
		}
		if err != nil {
			return err
		}
		var docs []store.State
		if err := store.UnmarshalState(data, &docs); err != nil {
			return err
		}
		d, err := open(*to, false)
		if err != nil {
			return err
		}
		return importInto(d, docs, false)
	case "migrate":
		if *from == "" || *to == "" || *from == *to {
			return errors.New("state migrate needs two different sides: --from and --to")
		}
		src, err := open(*from, true)
		if err != nil {
			return err
		}
		docs, err := src.ExportState()
		src.Close()
		if err != nil {
			return err
		}
		d, err := open(*to, false)
		if err != nil {
			return err
		}
		return importInto(d, docs, true)
	}
	fmt.Fprint(os.Stderr, stateUsage)
	return fmt.Errorf("unknown state command %q", args[0])
}

// importInto imports docs into d and closes it; Close pushes to a remote target. With keep (migrate), a
// project the target already has is refused instead of replaced: moving a second machine's board into a
// shared one must not overwrite a teammate's project.
func importInto(d *store.DB, docs []store.State, keep bool) error {
	if keep {
		ps, err := d.Projects()
		if err != nil {
			d.Close()
			return err
		}
		for _, s := range docs {
			if slices.ContainsFunc(ps, func(p store.Project) bool { return p.ID == s.Project }) {
				d.Close()
				return fmt.Errorf("the target already has project %q; to replace it, use state export and state import", s.Project)
			}
		}
	}
	if err := d.ImportState(docs); err != nil {
		d.Close()
		return err
	}
	if err := d.Close(); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "imported %d project(s)\n", len(docs)-1)
	return nil
}
