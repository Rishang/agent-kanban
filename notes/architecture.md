# Storage architecture

Where the board's state lives, and how each backend keeps it consistent.

## Layers

```mermaid
flowchart TD
    UI["API · MCP · Web UI"] -->|"exported *DB / *Store methods"| Domain["store domain<br/>tasks, plans, comments, permissions"]
    Domain -->|"DB.write: writable? → begin → txn → commit → nudgeSync"| DB["DB (db.go)<br/>*sql.DB + optional Adapter + RunSync"]
    DB --> Local["no URL<br/>local SQLite kanban.db"]
    DB --> Turso["Turso<br/>libsql / https / http"]
    DB --> Obj["object adapter<br/>s3:// · file:// (replica.go)"]
    DB --> PG["Postgres adapter<br/>postgres:// (postgres.go)"]
```

The domain code only ever runs SQL against the `*sql.DB` that the adapter's `Connect` returns. No SQL or driver code lives outside `internal/store`.

## Adapter contract (`internal/store/adapter.go`)

```go
type Adapter interface {
	Connect(ctx) (*sql.DB, error)          // the SQL engine the store runs on
	Push(ctx) error                        // send local changes to the remote
	Pull(ctx) (changed bool, err error)    // fetch remote changes
}
```

Push and Pull run under `DB.mu`, so they never overlap a write. Adapters can also implement these optional interfaces, which the store finds by type assertion:

| Interface | Used by | Purpose |
|---|---|---|
| `attacher{attach(*DB) error}` | object | after the schema exists: take the lock, do the first pull |
| `gate{writable() error}` | object | refuse writes while another server holds the lock, or a newer agent-kanban wrote the board (`ErrReadOnly`) |
| `releaser{release(ctx)}` | object | on Close, after the final push: drop the lock |
| `queuer{queue(*sql.Tx) error}` | postgres | first statement of every write txn: `pg_advisory_xact_lock` |
| `committer{commit(*sql.Tx, pid) error}` | object | last step of every write txn: upload the write's project (every project when `pid` is `""`); an error rolls it back |
| `recorder{recorded(eventID)}` | postgres | hears this server's own event ids, so Pull doesn't count them as remote changes |
| `importer{imported(*sql.Tx) error}` | postgres | after `ImportState`: move the id sequences past imported ids |
| `remote{remoteOnly()}` | object, postgres | keeps no local file: the board reports the redacted URL as its database |

### Factory

```mermaid
flowchart LR
    URL["SyncConfig.URL"] --> Parse["url.Parse"] --> F{"factories[scheme]"}
    F -->|"libsql · https · http"| T["Turso replica"]
    F -->|"s3 · file"| O["objectAdapter"]
    F -->|"postgres · postgresql"| P["pgAdapter"]
```

Each adapter file registers its schemes in `init()` with `Register(scheme, Factory)`. A new backend is one new file. The store and its callers don't change.

`SyncConfig.URL` comes from `AGENT_KANBAN_STATE`, or from `AGENT_KANBAN_TURSO_URL` for Turso. The server refuses to start if both are set.

## Canonical state (`internal/store/state.go`)

```go
State{Version, Project, Rows map[table][]map[column]any}
```

- A row-level JSON dump that keeps the original ids, ordered by key, so exports are byte-stable.
- `StateVersion` is 3: 2 came with stories (`stories` rows, `tasks.story`), 3 with links between tasks (`tasks.blocked_by`). v0.5.0 was released with 2, so it and older servers open an upgraded S3/folder board read-only. An older server refuses a newer document on import. On an S3/folder board holding one it goes read-only and skips that document (`Pull` in `replica.go`): the project stays as it was in memory, and is missing after a restart; a version 1 document imports, its tasks outside any story, and a version 1 or 2 document's tasks have no links.
- One document per project, plus one members document.
- `ImportState` runs in one transaction: every delete first, then the inserts. It skips unknown columns with a one-time warning, so a newer export still loads.
- An import merges members (other members stay), and moves comment and event ids past the target's when they clash (`reply_to` follows). `state migrate` refuses a project the target already has; `state import` replaces it.
- The members document also carries the comment-id high-water mark (`meta.comment_id`), so a board rebuilt from its documents never reuses a deleted comment's id.
- Export sides open read-only (`OpenSource`): no schema change, no members added, no storage lock taken.
- `agent-kanban state export | import | migrate` uses this format. Either side can be a SQLite file, `s3://`, `file://` or `postgres://`. Turso sides are refused.

## Object adapter: S3 and folders (`replica.go`, `internal/objstore`)

The bucket is the board's only state. The server keeps nothing on disk: it loads the bucket into an in-memory SQL database when it starts, and the store's SQL runs there.

```mermaid
flowchart LR
    S["server"] --> M["in-memory SQL<br/>loaded from the bucket at start"]
    M -->|"every write: Put If-Match etag, then commit"| B
    B -->|"Pull: List etags, load changed projects"| M
    subgraph B["s3://bucket/prefix or file:///path"]
        L["lock.json<br/>one-writer lease"]
        MB["members.json"]
        J["projects/id.json<br/>canonical State"]
    end
```

```mermaid
sequenceDiagram
    participant C as caller
    participant A as server A (writer)
    participant B as bucket
    C->>A: write
    A->>A: BEGIN, run the write
    A->>B: Put projects/id.json If-Match etag
    alt uploaded
        B-->>A: new etag
        A->>A: COMMIT
        A-->>C: ok
    else failed, or 412 (changed under A)
        A->>A: ROLLBACK
        A-->>C: error, nothing changed
    end
```

- **A write is in the bucket before the caller is told it worked.** If the upload fails, the transaction rolls back and the caller gets the error. There is no "saved locally, not yet synced" state, and nothing to lose in a crash.
- **One writer per bucket.**
  - The server creates `lock.json` with `If-None-Match: *` and renews it with `If-Match: <etag>` once every sync round. The lease is `max(2m, 4 × sync interval)`.
  - An expired lease can be taken over.
  - Every other server is read-only: writes get `ErrReadOnly`, which the API returns as 423 Locked, and pulls keep the board current.
- **A stale writer can't overwrite a newer one.** Documents are written with `If-Match` on the version the server last saw. A writer that stalled past its lease gets 412, its write fails, and its next pull loads the new writer's state.
- **An older agent-kanban never strips a newer one's data.** A server that loads a document with a column or table it doesn't know goes read-only and gives up the lock.
- **Conditional writes are probed when the server attaches.** A store that ignores `If-Match` is refused.
- **Release is conditional:** the lock is dropped only if `lock.json` still names this server.
- **Offline means read-only.** Writes need the bucket; reads keep working from memory.
- `objstore.Bucket` has two implementations:
  - `s3.go`: stdlib SigV4, path-style when `endpoint=` is set (RustFS, MinIO, R2).
  - `fs.go`: token lock files with a `.break` guard for breaking stale locks, plus temp file and rename.
- `ponytail:` ceilings, and the upgrade for each:
  - one writer: per-project compare-and-swap could allow several, once comment and event ids are per project;
  - every write exports every project and uploads the whole changed one: export only the write's project, then per-task objects;
  - the in-memory database has one connection, so reads wait while a write uploads: commit in memory first and reload the project if its upload fails.

## Postgres and Supabase adapter (`postgres.go`)

```mermaid
sequenceDiagram
    participant A as server A
    participant PG as Postgres
    participant B as server B
    A->>PG: BEGIN, then pg_advisory_xact_lock(7041)
    B->>PG: BEGIN, then pg_advisory_xact_lock(7041)
    Note over B,PG: B waits
    A->>PG: writes, COMMIT (lock released)
    PG-->>B: lock granted, B sees A's commit (READ COMMITTED)
    B->>PG: writes, COMMIT
    B->>PG: Pull fingerprint (every 2s)
    Note over B: B's UI refreshes with A's change
```

- Many servers write at once. The advisory lock serialises writes. Under READ COMMITTED, each statement sees the previous writer's commit. Serialization and deadlock errors (40001, 40P01) are retried as a safety net.
- A pgx stdlib connector wrapper translates the SQLite dialect:
  - `?` → `$n`;
  - `INTEGER PRIMARY KEY` → identity, `INTEGER` → `BIGINT`, `REAL` → `DOUBLE PRECISION`;
  - bool arguments → 0/1.
- It uses `QueryExecModeExec`, so it works behind pgbouncer and the Supabase pooler.
- Pull looks for events newer than the last poll that this server didn't write, plus changed project and member counts, to tell this server's UI about other servers' writes. The default interval is 2s.
- Schema upgrades use `ADD COLUMN IF NOT EXISTS`, so servers upgrading together don't fail on each other's migration.
- After an import, `resetSequences` realigns the identity columns.
- Ids are never reused: comments take theirs from a high-water mark (meta `comment_id`), and inserts use `RETURNING id`.

## Project files: plans and tickets in the repo (`planfile.go`, `ticketexport.go`)

This is separate from where the board state lives. With Settings → Storage → Project files, each project also mirrors to files in its own folder:

```mermaid
flowchart LR
    DB["board state<br/>(any backend)"] -->|"board edit / status"| P[".agent-kanban/plans/id-title.mdx"]
    P -->|"RefreshPlans: repo edit = new version, awaiting approval"| DB
    DB -->|"one way"| T[".agent-kanban/tasks/id.yml"]
    DB -->|"one way"| S[".agent-kanban/stories/id.yml"]
```

- **Stories in files:** tickets and plan front matter name the task's `story:`. The board writes it and reconcile (`linkPlanFiles` → `setPlanFileStory`) puts back a hand edit (for a task without a story it removes only a line naming a board id, so a linked document keeps a `story:` of its own); `ParsePlan` ignores it, so a file can't move a plan to another story, just as it can't approve one. Every story gets a one-way `stories/<id>.yml` (`renderStories`, written by the same `syncDir` as tickets).

- **Default:** every new project starts in Project files mode, so the default setup is local SQLite plus files in the repo. A project without a folder writes no files until it gets one.
- **One project per repo across machines:** `AddProject` looks a project up by its folder (`projects.dir`), then by `projects.origin`. That is the git remote, normalised to `host/owner/repo` with any credentials removed, so every teammate's checkout of one repo lands on the same project on a shared backend.
- **Files go to this machine's checkout** (`projectdir.go`):
  - `projectDir` uses the folder this server registered for the project;
  - otherwise it uses the stored `dir`, but only if that folder exists on this machine;
  - otherwise it writes no files.

  `Projects()` lists this machine's folder, so `watch` matches it.
- `ponytail:` the per-machine folder is kept in memory and set again each time the server registers its folder at start. A project added from another folder falls back to its stored `dir` after a restart. Save the mapping locally if that ever matters.

## Where everything is stored, by factory

Every diagram's dotted arrow is the per-project storage setting (Project files by default), which works the same with every factory.

### No URL (default): local SQLite

```mermaid
flowchart LR
    S["server"] --> DB["~/.config/agent-kanban/kanban.db<br/>SQLite: all tables"]
    DB -.->|"Project files"| R["repo/.agent-kanban/<br/>plans/*.mdx · tasks/*.yml"]
```

### Turso: `libsql://`, `https://`, `http://`

```mermaid
flowchart LR
    S["server"] --> DB["kanban.db<br/>SQLite embedded replica: all tables"]
    DB <-->|"Push / Pull: SQLite pages"| T["Turso Cloud or tursodb --sync-server<br/>same SQLite database: tasks, plans, comments, events, members"]
    DB -.->|"Project files"| R["repo/.agent-kanban/"]
```

### Object storage: `s3://bucket/prefix`

```mermaid
flowchart LR
    S["server<br/>in-memory SQL, no local file"] <-->|"write: upload then commit · Pull: canonical JSON, SigV4"| B
    subgraph B["S3 · RustFS · MinIO · R2"]
        L["lock.json: writer lease"]
        M["members.json"]
        P["projects/id.json: one project's rows"]
    end
    S -.->|"Project files"| R["repo/.agent-kanban/"]
```

### Folder: `file:///path`

```mermaid
flowchart LR
    S["server<br/>in-memory SQL, no local file"] <-->|"write: upload then commit · Pull: canonical JSON, lock files"| F
    subgraph F["folder · NFS · AWS S3 Files mount"]
        L["lock.json"]
        M["members.json"]
        P["projects/id.json"]
    end
    S -.->|"Project files"| R["repo/.agent-kanban/"]
```

### Postgres / Supabase: `postgres://`, `postgresql://`

```mermaid
flowchart LR
    A["server A"] -->|"live SQL, advisory lock per write"| PG["Postgres or Supabase<br/>all tables in the URL's schema: tasks, plans, comments, events, members"]
    B["server B"] -->|"live SQL"| PG
    A -.->|"Project files"| RA["A's repo/.agent-kanban/"]
    B -.->|"Project files"| RB["B's repo/.agent-kanban/"]
```

### Supabase mirror (per-project setting, any factory)

```mermaid
flowchart LR
    DB["board (any factory)"] -->|"one way, REST"| SB["Supabase<br/>kanban_plans · kanban_tickets rows"]
```

| Factory (`AGENT_KANBAN_STATE` / `_TURSO_URL`) | On this machine | Remote | Remote format |
|---|---|---|---|
| none (default) | `~/.config/agent-kanban/kanban.db` | — | — |
| `libsql://` `https://` `http://` (Turso) | `kanban.db` (embedded replica) | Turso Cloud or `tursodb --sync-server` | SQLite database, synced page-wise |
| `s3://bucket/prefix?endpoint=…` | nothing (in memory only) | AWS S3, RustFS, MinIO, R2 | canonical JSON: `lock.json`, `members.json`, `projects/<id>.json` |
| `file:///path` | nothing (in memory only) | folder, NFS, AWS S3 Files mount | same JSON layout as S3 |
| `postgres://` `postgresql://` | nothing (no local copy) | Postgres or Supabase database | the board tables, in the URL's schema |

Every factory stores the same tables:
- `meta`: settings, counters, sync marks
- `projects`, `columns`, `labels`, `stories`, `plans`, `tasks` (`story` links a task to its story, `plan_id` to its plan, `blocked_by` to the tasks it waits for), `comments`, `events`, `members`

Each project's per-project storage setting (Settings → Data) adds copies on top of any factory:

| Setting | Where | Format |
|---|---|---|
| Project files (default) | `<repo>/.agent-kanban/` on this machine | `plans/<id>-<title>.mdx` (both ways), `tasks/<id>.yml` for open tickets and `stories/<id>.yml` (one way) |
| SQLite | none beyond the factory | — |
| Supabase | Supabase REST | rows in `kanban_plans` and `kanban_tickets` (one way), each with its `story` |

Backups from any factory: `agent-kanban state export` writes canonical JSON.

## Picking a backend

| Need | Use |
|---|---|
| one person, one machine | no URL (local SQLite) |
| one person, several machines | Turso, or S3/folder (one writer at a time) |
| a team writing at the same time | `postgres://` (Supabase works) |
| backup or move between backends | `agent-kanban state export` / `migrate` |

## Tests

- Unit tests: SigV4 against the AWS test vector, bucket conditional writes, State round-trip, and the object adapter on a `file://` bucket: two servers, a write in the bucket before it returns and nothing on local disk, a refused upload rolled back, a stale writer refused, and a newer board opened read-only.
- Live tests (opt-in by env):
  - RustFS / S3: `TestS3Live`, `TestObjectAdapterS3Live`;
  - Postgres: `TestPostgresLive`.

## Plans (`plans.go`)

A plan is a row in `plans`; `tasks.plan_id` puts a task on one plan at most, and a plan covers one or more tasks.

```mermaid
erDiagram
    PLAN |o--|{ TASK : "covers (tasks.plan_id)"
    STORY |o--o{ TASK : "groups (tasks.story)"
```

- **Reading:** `taskSelect` joins the plan, so `Task.Plan*` holds the same text, status and version on every task on it, and ticket files, the Supabase mirror (one row per task) and MCP need no second lookup. `PlanTasks` groups tasks by plan where a plan must count or show once.
- **Lead task:** `leadOrder` (human-only tasks last, then oldest) picks the task a plan id stands for where a task is needed: `planTask` in `SetPlan` and `findSubject`, and the one `story:` line of a shared plan file.
- **Invariants:** a plan has at least one task (`removePlan` and `dropUnusedPlans` delete the rest); passage threads belong to the plan, not to a task (`movePassages` moves them when a task joins, and back when the plan goes); one linked file is one plan (`joinFilePlan`). An agent can't put a human-only task on a plan or take one off.
- **Sub-tasks** without a plan are under their parent's (`planOver` in MCP, the drawer). That is worked out on read, and decides what `next_task` holds back: work under a plan that is not approved (`heldByPlan`, `PlanBlocksBuild`).
- **Steps:** a sub-task an agent creates under a planned task records that plan in `tasks.step_of`. It stays that plan's step when an agent moves it or takes its parent off the plan, and is held while either that plan or its parent's is not approved. It follows its parent to another plan only if that one is not approved yet (`putOnPlan`), and is freed when a person moves it or the plan goes (`freeSteps`). Deleting a plan deletes its steps nobody has begun (`PlanSteps`, the one rule for the store and the board's dialog); an agent needs the *delete* permission. `markSteps` fills the column for plans from before it, from Activity.
- **Older data:** a plan used to be columns of its task. `adoptPlans` moves those into `plans`: when the database is opened, when a document or board export is loaded, and at the start of each write, in case an older server shares the database. The columns stay, unused except `plan_version`, which keeps the numbering on a task whose plan was removed.

## Blocked tasks (`blockers.go`)

`tasks.blocked_by` is a JSON list of the task ids a task waits for (`Task.BlockedBy`).

- **Blocked is worked out on read**, never stored: `OpenBlockers` gives each task its own and its parent's blockers that are not in a finished column (`Finished`: done or closed). An id that no longer exists counts as finished. A parent's open sub-tasks are a separate rule (`openSubs` in MCP).
- **Loops are refused** (`setBlockers`, `checkImportBlockers`). A task waits for its own blockers, its parent's blockers and its sub-tasks. The check ignores columns, since a finished task can be reopened. It runs when links are added or the parent changes, and looks only for loops through that task or its sub-tasks, so a loop an older server left elsewhere blocks no other edit. Removing links is always allowed.
- **Deleting tasks** takes them off the other lists (`dropGoneBlockers`, called by `deleteTasks`). An older server on a shared database doesn't, which is why a missing id counts as finished.
- **Only agents are held back:** MCP refuses to start a blocked task, or to finish one that was never started (`started`), and `next_task` skips it. A task started before its blocker was reopened continues with a note. The store and `/api` don't check, so a person can start one.
- **The Graph view** draws what the board already sent: no endpoint, nothing stored. `web/graph.js` is the layout, adapted from Kanvas (MIT, notice in the file), without DOM code so `node --test web/graph.test.mjs` can check it. The `Graph` component in `index.html` runs it again only when what it draws changes (links, stories, finished or folded tasks), not on every edit.

## Stories (`stories.go`)

A story groups tasks; stories are optional. A story's plans are those of its tasks.

```mermaid
erDiagram
    STORY |o--o{ TASK : "groups (tasks.story)"
    TASK |o--o{ TASK : "sub-task (parent)"
```

- **Ids** come from the project's `seq:<project>` counter, shared with tasks, inside the write: serialised locally, queued on Postgres, single writer on S3, so two servers never hand out the same id.
- **Invariants** the store enforces on every write path: stories are optional, and a sub-task is in its parent's story (`CreateTask`, `UpdateTask` moves sub-tasks with the parent, and refuses an agent when a human-only sub-task would move; import checks it too). Only `via=ui` sets a story's status; the rollup (`StoryRollup`) is derived and leaves superseded plans out.
- **Delete** (`DeleteStory`): one write unlinks the tasks (their plans stay) and deletes the row and its comments; reconcile then drops the `story:` line from their plan files. The store refuses an agent's delete of a story holding a human-only task.
- **Progress** is counted once, in `StoryRollup`: `Board` carries it per story (and `storyStatuses`), so the board and `list_stories` agree.
- **Events** for a story carry its id in `Event.TaskID`: an event names one board item, and ids are unique across tasks and stories. A plan's events carry the id of the task it was changed through (the lead task when it was named by its own id).
- **Comments** (`comments.go`) work the same way: `comments.task_id` holds a task's, a plan's or a story's id, so one table, one id sequence and one set of functions (`AddComment`, `ResolveComment`, `DeleteComment`) serve all; `findSubject` looks the id up to learn what a passage quotes (a task's plan, with its version, or a story's description) and whose `updated` moves. Loaders take the comments as a map (`commentsByItem`), so the board reads the table once for tasks and stories. Deleting a story deletes its comments. MCP shares the agent's view too: `get_plan` and `get_story` both end with `openPassages` (open passage threads, and to revise then reply). On the board, `<kb-passages>` (passage comments on any rendered text) and `<kb-thread>` (a comment list and box) are shared by the plan view, the story view and the task drawer.
