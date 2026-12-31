<div align="center">

<img src="web/logo.svg" width="64" alt="agent-kanban logo">

# agent-kanban

**Hand your agent a ticket. Watch it ship.**

A local kanban board your coding agents work on alongside you: Claude Code, Codex, opencode, pi,
anything that speaks [MCP](https://modelcontextprotocol.io). One Go binary, one local or remote SQLite database.

[Quick start](#quick-start) · [Demos](#see-it-work) · [Download](https://github.com/Rishang/agent-kanban/releases/latest)

</div>

### 🤖 An agent takes the next task, end to end

![opencode in the terminal picks SHOP-1, fixes it and moves it to Review while the board updates live](.github/images/agent.gif)

> Left: the real **opencode** TUI. One prompt, *"Pick the next task from the kanban board and finish it"*.
> Right: the board, live. opencode calls `next_task`, writes a failing test, fixes the bug, ticks the checklist
> with `update_progress` and hands the task to **Review** with `finish_task`. Nobody touched the board.

## Quick start

Install a prebuilt binary (Linux amd64/arm64, macOS arm64, Windows amd64):

```sh
# Linux / macOS
curl -fsSL https://raw.githubusercontent.com/Rishang/agent-kanban/main/install.sh | bash
```

```powershell
# Windows (PowerShell)
irm https://raw.githubusercontent.com/Rishang/agent-kanban/main/install.ps1 | iex
```

Both scripts download the release archive, verify its SHA-256 against `checksums.txt`, and install into a user-level directory (no admin rights or sudo needed as long as that directory is writable). Set `VERSION=v1.2.3` to pin a release and `INSTALL_DIR` to choose the folder. You can also grab an archive from [Releases](https://github.com/Rishang/agent-kanban/releases/latest), or build with `task build`.

Both scripts also start the server automatically: a systemd user service on Linux and WSL2 (WSL needs `systemd=true` in `/etc/wsl.conf`), a LaunchAgent on macOS, and a logon scheduled task on Windows. Set `AUTOSTART=0` to skip it.

```sh
cd ~/code/my-app && agent-kanban # board at http://127.0.0.1:7777/#my-app
npx skills add Rishang/agent-kanban   # installs the kanban, kanban-plan and kanban-stories skills for Claude Code, Codex, opencode, pi and other agents (-g: for all projects)
```

The skills are not built into the binary. [`npx skills`](https://github.com/vercel-labs/skills) installs [`skills/kanban`](skills/kanban/SKILL.md), [`skills/kanban-plan`](skills/kanban-plan/) and [`skills/kanban-stories`](skills/kanban-stories/SKILL.md) from this repository's `main` branch into each agent's skills folder, so skill updates need no new release; `npx skills update` picks them up.

**@mentions:** write `@claude` (or `@agent`) in a board comment and the agent answers it. See [@mentions](#mentions).

The skill on `main` stays compatible with released binaries: guidance for newer tools is conditional, so agents on an older release skip what their server doesn't have.

Connect an agent (inside the repo):

```sh
claude mcp add --transport http kanban "http://127.0.0.1:7777/mcp?agent=claude&project=my-app"
```

<details><summary>Codex, opencode, others</summary>

```toml
# ~/.codex/config.toml
[mcp_servers.kanban]
url = "http://127.0.0.1:7777/mcp?agent=codex&project=my-app"
```

```json
// opencode.json
{ "mcp": { "kanban": { "type": "remote", "url": "http://127.0.0.1:7777/mcp?agent=opencode&project=my-app" } } }
```

Anything else: `http://127.0.0.1:7777/mcp?agent=<name>&project=<project>`.
</details>

<details><summary>UTCP</summary>

The same tools are served over [UTCP](https://www.utcp.io): a manual at `GET /utcp` with an HTTP call template per tool,
so a UTCP client calls `POST /utcp/<tool>` directly, without an MCP session. Same `agent` and `project` query as `/mcp`.

```python
client = await UtcpClient.create(config={"manual_call_templates": [{
    "name": "kanban", "call_template_type": "http", "http_method": "GET",
    "url": "http://127.0.0.1:7777/utcp?agent=my-agent&project=my-app"}]})
await client.call_tool("kanban.create_task", {"body": {"title": "Fix login"}})
```

A tool's arguments go under `body` and are sent as the JSON body; arguments passed outside `body` are rejected with a 400 that says so.
A tool without arguments is called with `{}`. Results come back as text, and a tool error is an HTTP 400 with the message.

With [auth](#agent-auth) on, the manual declares it as `Bearer ${TOKEN}`, which the client fills from its own variables,
namespaced by the manual name (`kanban_TOKEN` for a manual named `kanban`). Add the same auth to the manual call template so discovery passes too:

```python
{"name": "kanban", "call_template_type": "http", "http_method": "GET",
 "url": "http://127.0.0.1:7777/utcp?agent=my-agent&project=my-app",
 "auth": {"auth_type": "api_key", "api_key": "Bearer ${TOKEN}", "var_name": "Authorization", "location": "header"}}
# with config "variables": {"kanban_TOKEN": "<token>"} or env kanban_TOKEN
```
</details>

<a id="agent-auth"></a>
<details><summary>Agent auth (optional)</summary>

Off by default: the server only accepts localhost, and any local program can call `/mcp`.
Set `AGENT_KANBAN_TOKEN` (env or `~/.config/agent-kanban/.env`) and `/mcp` and `/utcp` then need `Authorization: Bearer <token>`:

```sh
claude mcp add --transport http kanban "http://127.0.0.1:7777/mcp?agent=claude&project=my-app" \
  --header "Authorization: Bearer $AGENT_KANBAN_TOKEN"
```

```toml
# ~/.codex/config.toml
[mcp_servers.kanban]
url = "http://127.0.0.1:7777/mcp?agent=codex&project=my-app"
bearer_token_env_var = "AGENT_KANBAN_TOKEN"
```

Settings → MCP & skill shows the connect commands with the header when auth is on.
The token keeps agents off `/mcp` and `/utcp` only: the board's own `/api` stays open to local programs (the browser UI uses it),
so it is not a guard against untrusted code on this machine.
</details>

## Features

| | Feature | Details |
|---|---|---|
| 🤖 | **Agent-native** | MCP endpoint for Claude Code, Codex, opencode, pi or any client, plus a UTCP manual at `/utcp`; a skill teaches the workflow |
| 🛡️ | **Guardrails** | Per-project agent permissions; **human-only** tasks that agents skip |
| ⚡ | **Live** | Every change streams to open browsers over SSE; Activity shows who did what, via UI or MCP |
| 🗂️ | **Rich tasks** | Priorities, labels, assignees, due dates, checklists, comments, links, WIP limits |
| 📋 | **Plans** | Agents attach an implementation plan (MDX or an html-plan-report page) to a task; you review, edit and **Approve** it on the board before any code is written. Kept as specs in `.agent-kanban/plans/` synced both ways (the default), or in the database only (Settings → Storage) |
| 💬 | **@mentions** | Comment `@claude` or `@agent` on a task, a story or a highlighted passage and that agent's session (Claude Code, pi, opencode) answers in the thread |
| 📝 | **Markdown** | Sanitized GitHub-flavoured markdown with highlighted code, mermaid diagrams and SVG |
| 🔎 | **Search** | Every project at once, ranked, with filters like `is:open @claude #bug prio:high` (`is:done`, `is:closed`) |
| 📁 | **Multi-project** | Each repo is a project in one shared database; task URLs like `/#my-app/KB-12` |
| 🎨 | **Themes** | Warm light and dark themes, eleven accents |
| ☁️ | **Optional sync** | Turso Cloud sync to share boards across machines; local-only by default |
| 📦 | **One binary** | Server, UI and database engine embedded; the browser loads Vue, markdown and diagram libraries from jsDelivr (pinned, SRI-checked), so the UI needs an internet connection |

## See it work

### 🗂️ A board that reads like a doc

Drag cards between columns with WIP limits. Open one for markdown, syntax-highlighted code and
**mermaid diagrams**, right in the task.

![Drag a card, open a task with a mermaid diagram](.github/images/board.gif)

### 🔎 Find anything, across every project

`/` or `⌘K`. Ranked results with highlights, plus filters: `is:open` `@claude` `#bug` `prio:high` `project:docs`.

![Search across projects with filters](.github/images/search.gif)

### 📁 Every repo is a project

Run `agent-kanban` in a repo and it joins the board, named after the git root. Switch projects in one click.

![Switching between projects](.github/images/projects.gif)

### 📝 Review the plan before any code

The agent attaches its plan to the task. Highlight any passage, ask `@claude` about it, and the agent answers in
the thread. Approve on the board when it's right. See [Plans](#plans).

![Highlight a plan passage, ask @claude about it, and the agent replies in the thread](.github/images/plan.gif)

### 📚 Group the work into stories

Put related tasks in a story and see how far it is: tasks done, plans implemented, plans waiting for you.
See [Stories](#stories).

![The Stories view: a story with its description, progress, tasks and plans](.github/images/stories.png)

### 💬 @mention an agent, it answers

Write `@claude` (or `@agent`) in a task comment and the agent's session picks it up, does the work and replies in
the thread. Plain comments stay quiet. See [@mentions](#mentions).

![A plain comment, then an @claude comment that the agent answers in the thread](.github/images/mentions.gif)

### 🎨 Make it yours, and set the rules

Light or dark, eleven accents, your own columns and labels. **Per-project permissions** decide what agents
may do, and tasks marked **human-only** are off limits to them.

![Themes, accents, members and agent permissions](.github/images/settings.gif)

## MCP tools

Agents work in a four-call loop: **`next_task` → `start_task` → `update_progress` → `finish_task`**.

| Tool | What it does |
|---|---|
| `get_board` | Columns (counts, WIP limits, roles), labels, members, priorities and your permissions. Call first. |
| `next_task` | What to work on: your in-progress task, otherwise the most urgent unassigned todo that waits for no other task and whose plan, if any, is approved, with the reason |
| `start_task` | Assign yourself, move the task to in progress and post how you will approach it, in one call; refused while the task is [blocked](#blocked-tasks) |
| `update_progress` | Tick checklist items (by index or text), add items, post a note |
| `finish_task` | Summary + PR link, move to review (or Done with `done: true` and the *finish* permission) |
| `close_task` | Won't do (duplicate, obsolete, out of scope): posts the reason and moves the task to **Not planned**. Needs the *close* permission, off by default |
| `my_tasks` | Your open tasks, for resuming work |
| `list_tasks` | Filter by column, assignee (`me`, `none`), label or text; hides human-only tasks |
| `get_task` | Full description, checklist, comments, and the tasks it waits for and holds up |
| `list_labels` | Labels with task counts |
| `list_plans` | Every plan with its id, title, the tasks it covers and one-line description; search with `q` (BM25-ranked), `regex` or `status` |
| `list_stories` / `get_story` | Stories with their status and progress (tasks done, plans implemented); one story with its tasks and their plans |
| `create_story` / `update_story` / `delete_story` | Group tasks into a story; `delete_story` unlinks its tasks; the tasks and their plans stay (needs the *delete* permission; refused over a human-only task). A story's status is set by a human |
| `set_plan` / `get_plan` | Attach a markdown/MDX implementation plan to a task, or to several with `tasks`, from a file in the project or inline; each change is a new numbered version (the plan keeps its own changelog), and a human approves the plan on the board before the agent builds. Reviewers can select text in the plan and comment on that passage; `get_plan` lists the open comments and the agent answers with `add_comment reply_to`. An agent's plan is refused, with the list of fixes, when a mermaid diagram won't render (type, quoting, balanced quotes/braces, ER relations); style advice (direction, size, themes) comes back with the saved version |
| `create_task` / `create_tasks` | Create one task, or up to 50 with per-item errors; `parent` makes a sub-task, `story` puts it in a story, `blocked_by` names the tasks it waits for (in `create_tasks` also by an earlier item's title) |
| `update_task` / `move_task` / `check_item` / `add_comment` | Lower-level edits |
| `delete_task` | Off by default; enable in Settings → MCP & skill |

Inputs are forgiving (`"In Progress"`, `"#Bug"`, `12` or `SHOP-12`, assignee `me`), and a wrong value comes back
with the list of valid ones. Every change lands in **Activity** with who did it and how (UI or MCP; UTCP calls count as MCP).
Plans: the separate [`kanban-plan`](skills/kanban-plan/SKILL.md) skill teaches agents to write a plan, attach it with `set_plan` and wait for your **Approve** on the board.
Stories: the [`kanban-stories`](skills/kanban-stories/SKILL.md) skill covers creating, editing and deleting stories, when you ask for it.
Prompts: **`plan`** breaks a goal into tasks (it does not write an implementation plan; that is the `kanban-plan` skill), **`standup`** summarizes the board.

## Blocked tasks

A task can wait for other tasks. Set **Blocked by** in its drawer, or let your agent do it with `blocked_by`.

- **Blocked** means that a task it waits for is not in a done or closed column yet. Review doesn't count as finished.
  A sub-task also waits for what its parent waits for.
- **On the board:** a blocked card shows a lock and the tasks it waits for. The drawer has **Blocked by** and
  **Blocks**, and you can add and remove links in both. You can still move a blocked card yourself.
- **Graph:** the **Graph** rail draws the linked tasks, one lane per story, with arrows from each task to the ones that
  wait for it. Open a card to highlight everything it waits for and everything that waits for it.
- **Agents:** `next_task` skips blocked tasks. Agents can't start one, create one in progress, or finish one that was
  never started. Work that was started before continues, with a note, also when a review asks for changes. Agents can change links; **Activity** shows the old and the new list.
- **Loops are refused**, also through a parent or a sub-task: `KB-12 can't wait for KB-14: that is a loop (KB-12 → KB-14 → KB-12)`.
- **Deleting a task** removes it from the lists of the tasks that waited for it.
- **Upgrading:** upgrade every machine on a shared board together. Board documents (`state export`, S3/folder) move to
  version 3: v0.5.0 and older open such a board read-only and can't load the new documents, so a project stops
  updating there and is missing after a restart, until you upgrade. They refuse to import them too. On Turso or
  Postgres an older version keeps working, but doesn't know the links, so its agents can start blocked tasks.

## Plans

An agent writes the plan and adds its steps as sub-tasks or a checklist, you approve it on the board, then the agent builds. The
[`kanban-plan`](skills/kanban-plan/SKILL.md) skill teaches agents this loop.

- **Formats:** markdown or MDX (front matter and leading `import`/`export` lines are stripped; mermaid, code and
  SVG render), or a whole html-plan-report page, shown as a page with its `_assets` inlined. Up to 1 MB.
- **One plan, several tasks:** a task has at most one plan, and a plan can cover several tasks. They share its text,
  version, approval and comments, so you review it once. Put tasks on a plan from the plan's **Tasks** menu or a task's
  drawer; agents use `set_plan tasks=["13","14"]`. Linking the same plan file to a second task shares the plan too. A
  sub-task without its own plan is under its parent's.
- **Ids** are the project's prefix plus `P`: `KBP-7`, from the same counter as tasks and stories.
- **Versions:** every content change is a new numbered version and goes back to **awaiting**. Removing a plan keeps
  the numbering, so comments still say which version they were about.
- **Lifecycle:** `draft` → `awaiting` → `approved` → `implemented` (or `implemented-deviations`), and `superseded`
  when re-planned. Only a human approves, on the board, and only the exact version they were shown. A plan can be
  marked `implemented` only if that version was approved; when the build departs from it, the agent logs the
  deviation and marks it `implemented-deviations`, which keeps the approval.
- **Deleting a plan** also deletes the sub-tasks agents added for it that nobody has started (the board lists them first).
  Agents need the *delete* permission for that.
- **Review:** read and edit the plan in the task drawer, expand diagrams full screen with zoom and pan, and
  select any passage to comment on it. `get_plan` shows the agent the open comments, it answers with
  `add_comment reply_to`, and you resolve the thread. An edit based on an older version is refused instead of
  overwriting a newer one.
- **Stories:** a plan is in its tasks' story, when they have one. See [Stories](#stories).
- **Find:** the **Plans** rail on the board, and `list_plans` for agents (BM25 over title, description and body,
  `regex`, `status`).
- **Diagrams:** `set_plan` lints an agent's mermaid: it refuses a diagram that won't render and returns style advice; [diagrams.md](skills/kanban-plan/diagrams.md)
  says which diagram fits what.

## Stories

A **story** is a larger piece of work: it groups tasks, and with them their plans. Stories are optional: a task,
and its plan, need not be in one. A plan shared by several of its tasks counts once; a new story starts empty.

1. **Create it.** Open **Stories** on the left rail, type a title and press Enter. Or ask your agent: "make a story for
   faster search and split it into tasks".
2. **Describe it.** Write the goal and scope in markdown, and add labels.
3. **Add tasks.** Type them under the story's **Tasks and plans**, pick the story in a task's **Story** field, or let the
   agent create tasks with `story=KBS-1`.
   Sub-tasks come along with their parent.
4. **Follow it.** The story counts tasks done, plans implemented and plans waiting for your review. Click a task to
   open it, or its plan badge to read the plan.
5. **Close it.** Set the status yourself when the work is done; progress never changes it.

Pick a task's story in its drawer:

![The Story field in a task's drawer](.github/images/story-task.png)

Cards on the board show their story; click its name to open it:

![Board cards showing their story's name](.github/images/story-board.png)

Select text in the description to ask about it, and the agent answers in the thread:

![A comment on a passage of a story, answered by claude in the thread](.github/images/story-comments.png)

- **Rules:** a task is in at most one story, and a sub-task is always in its parent's (moving the parent moves
  them).
- **Status and progress:** a story's status (`open`, `in-progress`, `done`, `closed`) is set by a person on the
  board. Its progress (tasks done, plans implemented, plans awaiting review) is derived and never changes the status.
- **Board:** the **Stories** rail lists every story with its progress. Open one to edit its title and description,
  set its status and open its tasks' plans. A task's drawer has a **Story** field (that is how a task joins a story), and cards show their story.
- **Comments:** a story takes comments like a task's plan: select text in its description to comment on that
  passage (threads, resolve, outdated when the text changes), or add a comment on the whole story. Agents read them
  with `get_story` and answer with `add_comment reply_to`; only a person resolves one. Deleting a story deletes its comments.
- **Delete:** the tasks stay, with their plans, and leave the story; plan files lose their `story:` line.
- **Ids** are the project's prefix plus `S`: `KBS-9` is a story, `KB-12` a task, `KBP-7` a plan. All take their number from
  one counter, so a number is never used twice. Stories made before this keep their `KB-9` id.
- **Upgrading:** existing tasks and plans start outside any story, and every existing plan gets its `KBP-` id, keeping its
  text, version, approval and comments. Upgrade every machine on a shared board together: board documents
  (`state export`, S3/folder) move to a newer version, which older versions can't load, show or import, and on Turso
  or Postgres an older version no longer sees the plans.

**Where plans and tickets live** (Settings → Data → Storage, one choice per project for both):

| Mode | What happens |
|---|---|
| Board database only | In the board's database (SQLite, Turso, S3 or Postgres), with no extra copy; the default for a project without a folder |
| Project files (default) | Each markdown plan is also `.agent-kanban/plans/<id>-<title>.mdx`, synced both ways: an edit in the repo comes back as a new version (awaiting approval), and board edits and status changes are written into the file's front matter. A document can't approve itself: only `draft`, `awaiting` and `superseded` in front matter count. Existing plans get a file when you switch it on; a file already at that path is left alone. HTML pages are read from the repo, never rewritten. Open tickets are also written to `.agent-kanban/tasks/<id>.yml` and every story to `.agent-kanban/stories/<id>.yml`, one way: see [Tickets as YAML files](#tickets-as-yaml-files). A plan file's front matter also names its `story:`; like the status, the board writes it and puts back a hand edit |
| Supabase | Plans and open tickets are also pushed to two Supabase tables (one-way); see [Mirror to Supabase](#mirror-to-supabase) |

Projects made before Project files became the default switch to it once, the first time a newer server opens the board (a log line names each one); switch any back in Settings → Data → Storage.

The database keeps every plan and ticket in all three modes, so sync, export and the board always work. Each ticket
file (and Supabase ticket row) also carries its plan's status, version and approved version.

## @mentions

A board comment that mentions `@<agent>` or `@agent` (any case), on a task, a story or a highlighted passage of a plan or story description, starts a turn in that agent's session: it reads the task or story, does what the comment asks and replies in the thread. Plain comments trigger nothing; ask the agent in chat to read them. Only humans' comments trigger, so agents can't wake each other. With [sync](#sync-across-machines-optional), comments written on the other machines trigger too, so share a synced board only with people you'd let instruct your agents.

```sh
agent-kanban watch --agent claude [--project ID] [--task KB-12,...]
# KB-12 #41 (project my-app) rishang on "quoted passage": @claude please check
```

`watch` follows the board's event stream and prints one line per mention. `--project` defaults to the project of the current folder. After a reconnect it catches up from the boards, so a mention written while the server was down still arrives.

| Agent | Setup |
|---|---|
| Claude Code | None: the kanban skill has the agent run `watch` with its Monitor tool |
| pi | Copy [`extensions/pi/kanban-watch.ts`](extensions/pi/kanban-watch.ts) to `~/.pi/agent/extensions/` |
| opencode | Copy [`extensions/opencode/kanban-watch.js`](extensions/opencode/kanban-watch.js) to `~/.config/opencode/plugins/` |
| Others (Codex, …) | Nothing wakes them; ask them to read comments |

The extensions watch as `pi` / `opencode`; set `AGENT_KANBAN_AGENT` to use another name.

## Configuration

Everything lives in `~/.config/agent-kanban/` (override with `AGENT_KANBAN_CONFIG_PATH`):

| File | Holds |
|---|---|
| `kanban.db` | every project's board |
| `settings.json` | `addr` (default `127.0.0.1:7777`), `user`, `syncInterval` |
| `.env` | optional sync remote: `AGENT_KANBAN_TURSO_URL`, `AGENT_KANBAN_TURSO_TOKEN`, or object storage: `AGENT_KANBAN_STATE` (+ S3 credentials); optional Supabase mirror: `AGENT_KANBAN_SUPABASE_URL`, `AGENT_KANBAN_SUPABASE_KEY`; optional agent auth for `/mcp` and `/utcp`: `AGENT_KANBAN_TOKEN` |

Precedence: flags > environment > `.env` > `settings.json`.

**Edit the data setup from the board:** Settings → Data → Setup writes these `.env` keys for you: the storage URL, Turso URL and token, S3 keys, sync interval, and the Supabase mirror. A **Cloud sync** toggle turns sharing off without forgetting the setup (`AGENT_KANBAN_SYNC=off`); the board then runs on this machine's `kanban.db`. Secrets are write-only (the board shows that one is set, never its value). Supabase changes apply at once; a storage change applies when the server restarts. A key set in the server's real environment wins and isn't editable there. `.env` stays mode 0600, and the API that writes it only answers on loopback.

**Upgrading a shared Turso board:** upgrade every machine together. This version adds a column to `projects` that older versions can't insert into, so they can't add new projects until they upgrade too. Stories add a `stories` table and a `tasks.story` column. An older version keeps working on the board but doesn't know stories: a sub-task it creates under a parent in a story starts outside that story, until an upgraded server next updates the parent. Task links add a `tasks.blocked_by` column, which an older version ignores: see [Blocked tasks](#blocked-tasks).

Older versions kept everything in `~/.config/kanban/`; the first `agent-kanban` server start moves that folder to `~/.config/agent-kanban/`.

### Sync across machines (optional)

Local-only by default. Set a remote in `~/.config/agent-kanban/.env` and every machine keeps its own `kanban.db`,
pushes its edits shortly after they happen and pulls everyone else's every `syncInterval` (default `30s`). One remote
holds all projects.

**Option A: Turso Cloud** (managed)

```sh
turso db create kanban && turso db show kanban --url && turso db tokens create kanban
```

```sh
# ~/.config/agent-kanban/.env
AGENT_KANBAN_TURSO_URL=libsql://kanban-<org>.turso.io
AGENT_KANBAN_TURSO_TOKEN=eyJ...
```

**Option B: self-hosted** (`tursodb` sync server, same protocol as Turso Cloud)

```sh
# on the machine that holds the shared copy (download tursodb from github.com/tursodatabase/turso/releases)
tursodb ./kanban-remote.db --sync-server 0.0.0.0:8080
```

```sh
# ~/.config/agent-kanban/.env on every machine
AGENT_KANBAN_TURSO_URL=http://my-server:8080
# AGENT_KANBAN_TURSO_TOKEN is optional for a self-hosted server
```

Notes:
- The self-hosted server has no auth or TLS of its own: keep it on a private network or VPN
  (e.g. Tailscale), or put it behind a reverse proxy. Turso documents it for development and testing.
- The first start with sync needs the remote, to set up the local copy. Start with a fresh `--db` when you
  turn sync on; an existing local database is not merged in.
- Conflicts resolve as last push wins. Sync is new here; keep JSON exports (Settings → Data) as backups.

### Share one board with a team: Postgres or Supabase (optional)

For several people (and their agents) editing at the same time, point every server at one Postgres database:

```sh
# ~/.config/agent-kanban/.env on every machine
AGENT_KANBAN_STATE=postgres://user:pass@db.example.com:5432/kanban?sslmode=require
# Supabase: Project Settings → Database → connection string (direct, session or transaction pooler)
```

Every edit is a serializable transaction, retried automatically when two servers collide, so there are no
lost updates or duplicate task numbers. Each server polls for the others' edits every 2s
(`AGENT_KANBAN_SYNC_INTERVAL`), so boards and ticket files stay current. Move an existing board in with
`agent-kanban state migrate --from ~/.config/agent-kanban/kanban.db --to postgres://…`.

### Keep the board in S3 or a folder (optional)

Instead of Turso, the whole board (every project, task, plan, comment and event) can live in object storage.
It is stored as readable JSON: one file per project, plus `members.json` and a `lock.json`.

```sh
# ~/.config/agent-kanban/.env
AGENT_KANBAN_STATE=s3://my-bucket/kanban?region=eu-west-1            # AWS S3
AGENT_KANBAN_STATE=s3://kanban/team?endpoint=http://127.0.0.1:9000   # RustFS, MinIO, R2 (path-style)
AGENT_KANBAN_STATE=file:///mnt/s3files/kanban                        # a folder, NFS, or an AWS S3 Files mount
AGENT_KANBAN_S3_ACCESS_KEY_ID=...        # else AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY / AWS_SESSION_TOKEN
AGENT_KANBAN_S3_SECRET_ACCESS_KEY=...
```

- **One writer at a time.** Like Terraform's S3 state, the first server takes a lease in `lock.json`
  (a conditional write) and renews it every sync. Servers on other machines open the board **read-only**:
  they see each change within one sync interval, the board shows *read-only*, and their edits are refused.
  When the writer stops, the next server takes over.
- **The bucket is the only copy.** The server keeps nothing on disk: it loads the board into memory when
  it starts, and every edit is uploaded before it is confirmed. If the bucket can't be reached, the edit
  fails and the board stays readable.
- **Moving a board between backends:**

```sh
agent-kanban state migrate --from ~/.config/agent-kanban/kanban.db --to 's3://kanban/team?endpoint=http://127.0.0.1:9000'
agent-kanban state export > board.json        # backup of the configured board (stop the server first)
agent-kanban state import --to file:///mnt/kanban board.json
```

Try it locally with RustFS: `docker run -d -p 9000:9000 -e RUSTFS_ACCESS_KEY=rustfsadmin -e RUSTFS_SECRET_KEY=rustfsadmin rustfs/rustfs`, then create the bucket.

### Mirror to Supabase

Settings → **Storage → Supabase** pushes every plan (latest version, status, approval) and every open ticket (as its
[YAML file](#tickets-as-yaml-files) reads) to two Supabase tables each time they change, and everything that exists when
you switch it on. It sends only what changed: a deleted task, a removed plan, a ticket moved to done, an import or a
sync pull update or remove just the rows involved. The board stays the source of
truth; the mirror is one-way, so edits in Supabase don't come back. It is per project, and credentials are per machine.

1. Create the tables in the Supabase SQL editor:
   ```sql
   create table kanban_plans (
     project text not null, task_id text not null, project_name text, title text,
     story text, plan text, plan_format text, plan_status text,
     plan_version int, plan_approved int, updated timestamptz,
     primary key (project, task_id));
   create table kanban_tickets (
     project text not null, task_id text not null, project_name text, title text,
     story text, ticket text, updated timestamptz,
     primary key (project, task_id));
   alter table kanban_plans enable row level security; -- no policies: only the service key can read or write
   alter table kanban_tickets enable row level security;
   ```
   Tables made before stories need the new column: `alter table kanban_plans add column story text; alter table kanban_tickets add column story text;`
   (until then the mirror logs the missing column and retries each minute).
2. Add to `~/.config/agent-kanban/.env`: `AGENT_KANBAN_SUPABASE_URL=https://<ref>.supabase.co` and
   `AGENT_KANBAN_SUPABASE_KEY=<service_role or secret key>` (optionally `AGENT_KANBAN_SUPABASE_TABLE`, default `kanban_plans`, and `AGENT_KANBAN_SUPABASE_TICKETS_TABLE`,
   default `kanban_tickets`).

Failures (wrong key, missing table, offline) are logged by the server, and that table is sent again in full a minute later.
Storage is one choice per project, so it replaces the project-files option while it is on.

Projects set up before plans and tickets shared one setting keep a mode that deletes nothing: Project files if
either plans or tickets were kept as files, otherwise the old plan choice. Settings are also saved in the old form,
so older builds on synced machines keep the same mode.

### Tickets as YAML files

With Settings → **Storage → Project files** the board writes every open ticket of the project to
`.agent-kanban/tasks/<id>.yml`: its fields, status (`open`, `done` or `closed`, from the column's role), column,
sub-tasks, the tasks it waits for (`blocked_by`, left out when there are none), story, link, plan id, status, version and approved version, description, checklist and comments (with their id, the comment they reply to, and for a
comment on a plan passage the quoted text, section, plan version and whether it is resolved), so agents can read and grep tickets without the MCP
server and git shows how a ticket changed. The files are rewritten after every change, existing tickets are written
when you switch it on, and done, closed or deleted tickets lose their file.

```yaml
# generated by agent-kanban: change this ticket through MCP or the board; edits here are overwritten
id: KB-21
title: Export tickets as YAML files
status: open
column: In Progress
priority: medium
assignee: claude
labels: [feature]
parent: ""
blocked_by: [KB-18]
story: KBS-20
due: ""
human: false
created: "2026-11-27T00:03:00Z"
description: |-
  Multi-line markdown stays as typed.
checklist:
  - text: Ticket file format
    done: true
```

It is a one-way export: the board stays the source of truth, and edits made in a file are overwritten on the
ticket's next change. Switching it off stops the export and removes the generated files (files without its header are left alone). Ticket text can hold internal details:
commit the folder if you want ticket history in git, or add `.agent-kanban/tasks/` to `.gitignore`.

Stories are exported the same way, every story to `.agent-kanban/stories/<id>.yml`: title, status, labels, its
progress, and its tasks with each plan's id, status, version and file.

## Keyboard

| Key | Does |
|---|---|
| `n` | New task |
| `/`, `⌘K` / `Ctrl+K` | Search every project (`↑` `↓` move, `↵` open) |
| `f` | Filter this board; `↵` keeps the filter, `Esc` clears it |
| `p` | Projects panel |
| `,` | Settings |
| `Tab` (in a task title) | Jump to the description |
| `⌘↵` / `Ctrl+↵` | Save and close the task |
| `Esc` | Keep what you typed in a description or tags, cancel other fields, close panels |

## Development

```sh
task dev    # server on :7788 with a throwaway config in ./tmp
task test   # also: task fmt, task lint, task build
```

The server listens on loopback only, rejects foreign `Host` headers and non-JSON posts, and sanitizes all markdown.

### Editing the skill

`npx skills` installs `skills/` from `main`, so a skill edit reaches users of older releases too:

- Make guidance for a new tool or permission conditional, with a fallback: "If your tools include `close_task` and `get_board` lists `+close`, …; otherwise …". Agents can see their own tool list.
- Don't remove or rename guidance for a tool that a release still ships.
- Refer to permissions and column roles as `get_board` reports them, not as a fixed list.
- Before merging, compare the tools and permissions the skill names with the oldest supported release's `tools/list` and `get_board`.
