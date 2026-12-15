<div align="center">

<img src="web/logo.svg" width="64" alt="agent-kanban logo">

# agent-kanban

**Hand your agent a task. You steer, it ships.**

A local kanban board your coding agents work on alongside you: Claude Code, Codex, opencode, pi,
or anything that speaks [MCP](https://modelcontextprotocol.io). One small binary, nothing to sign up for.

📖 **Full documentation: [rishang.github.io/agent-kanban](https://rishang.github.io/agent-kanban/)**

[Docs](https://rishang.github.io/agent-kanban/) · [Quick start](#quick-start) · [Demos](#see-it-work) · [Download](https://github.com/Rishang/agent-kanban/releases/latest)

</div>

### 🤖 An agent takes the next task, end to end

![opencode in the terminal picks SHOP-1, fixes it and moves it to Review while the board updates live](.github/images/agent.gif)

> Left: **opencode**, given one prompt: *"Pick the next task from the kanban board and finish it"*.
> Right: the board, live. The agent picks the task, writes a failing test, fixes the bug, ticks the checklist and
> moves the task to **Review**. Nobody touched the board.

## Quick start

**1. Install** (Linux, macOS, Windows; no sudo needed)

```sh
curl -fsSL https://raw.githubusercontent.com/Rishang/agent-kanban/main/install.sh | bash      # Linux / macOS
```

```powershell
irm https://raw.githubusercontent.com/Rishang/agent-kanban/main/install.ps1 | iex             # Windows
```

**2. Start the board** inside a repo. Each repo becomes a project on the same board.

```sh
cd ~/code/my-app && agent-kanban      # opens at http://127.0.0.1:7777/#my-app
```

**3. Teach your agent the workflow**

```sh
npx skills add Rishang/agent-kanban
```

**4. Connect your agent** (Claude Code shown; run it inside the repo)

```sh
claude mcp add --transport http kanban "http://127.0.0.1:7777/mcp?agent=claude&project=my-app"
```

Codex, opencode, pi, Cursor, VS Code and others: copy the snippet for your harness from the [docs quick start](https://rishang.github.io/agent-kanban/quick-start/#4-connect-your-agent).
The board's **Settings → MCP & skill** also shows the command with your project filled in.

**5. Hand it a task.** Add a task on the board (press `n`), then tell your agent:

> Pick the next task from the kanban board and finish it.

## How you steer

- **Plan first.** For bigger work, ask the agent to *plan first*. It attaches a plan to the task, you comment on any
  part of it, and it builds only after you press **Approve**. [Plans →](https://rishang.github.io/agent-kanban/plans/)
- **Talk to it on the board.** Write `@claude` in a comment and the agent answers in the thread.
  [@mentions →](https://rishang.github.io/agent-kanban/mentions/)
- **Set the rules.** Choose what agents may do per project, and mark tasks **human-only** to keep agents off them.
  [Permissions →](https://rishang.github.io/agent-kanban/permissions/)
- **Group the work.** Put related tasks in a **story** and track its progress. [Stories →](https://rishang.github.io/agent-kanban/stories/)

## Features

| | |
|---|---|
| 🤖 **Works with your agent** | Claude Code, Codex, opencode, pi, or any MCP client |
| 📋 **Plans you approve** | The agent writes a plan, you review and approve it before any code is written |
| 💬 **@mentions** | Ask the agent something in a comment; it replies in the thread |
| 🛡️ **Guardrails** | Per-project permissions and human-only tasks |
| ⚡ **Live** | Every change shows up instantly, with an activity log of who did what |
| 🗂️ **Rich tasks** | Priorities, labels, due dates, checklists, sub-tasks, comments, diagrams |
| 🔎 **Search** | Every project at once, with filters like `is:open @claude #bug` |
| 🎨 **Yours** | Light and dark themes, eleven accents, your own columns and labels |
| ☁️ **Share it, if you want** | Local by default; sync across machines or share with a team ([storage options](https://rishang.github.io/agent-kanban/configuration/)) |

## See it work

### 🗂️ A board that reads like a doc

Drag cards between columns. Open one for markdown, code and diagrams, right in the task.

![Drag a card, open a task with a mermaid diagram](.github/images/board.gif)

### 🔎 Find anything, across every project

Press `/` or `⌘K`, and filter with `is:open` `@claude` `#bug` `prio:high`.

![Search across projects with filters](.github/images/search.gif)

### 📁 Every repo is a project

Run `agent-kanban` in a repo and it joins the board. Switch projects in one click.

![Switching between projects](.github/images/projects.gif)

### 📝 Review the plan before any code

Highlight any passage, ask `@claude` about it, and the agent answers in the thread. Approve when it's right.

![Highlight a plan passage, ask @claude about it, and the agent replies in the thread](.github/images/plan.gif)

### 💬 @mention an agent, it answers

![A plain comment, then an @claude comment that the agent answers in the thread](.github/images/mentions.gif)

### 🎨 Make it yours, and set the rules

![Themes, accents, members and agent permissions](.github/images/settings.gif)

## Learn more

Everything else lives in the **[docs](https://rishang.github.io/agent-kanban/)**:

- [The board](https://rishang.github.io/agent-kanban/board/) and [keyboard shortcuts](https://rishang.github.io/agent-kanban/keyboard/)
- [MCP tools](https://rishang.github.io/agent-kanban/mcp-tools/), [UTCP](https://rishang.github.io/agent-kanban/utcp/) and the [HTTP API](https://rishang.github.io/agent-kanban/http-api/)
- [Cloud sync](https://rishang.github.io/agent-kanban/sync/), [team boards on Postgres](https://rishang.github.io/agent-kanban/postgres/), [S3](https://rishang.github.io/agent-kanban/object-storage/) and [files in your repo](https://rishang.github.io/agent-kanban/project-files/)
- [Configuration](https://rishang.github.io/agent-kanban/configuration/) and the [CLI](https://rishang.github.io/agent-kanban/cli/)

## Development

```sh
task dev    # server on :7788 with a throwaway config
task test   # also: task fmt, task lint, task build
```

See [Development](https://rishang.github.io/agent-kanban/development/) for the code layout and how to edit the skills.
