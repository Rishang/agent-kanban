---
name: kanban
description: Track and update work on the project's local kanban board (agent-kanban MCP server). Use when starting, resuming or finishing any non-trivial coding work in a project that has this board, even if the user names no task ("add dark mode", "continue where we left off"); when breaking work into tasks; or when the user mentions the board, tickets, a task id like KB-12, a board comment or @mention, backlog, todo or "what should I work on", or asks to create, move, comment on or close a task.
---

# Local Kanban workflow

You reach this project's board through the `kanban` MCP tools. Humans watch it live in the browser, so keep it truthful.

## The loop

For any non-trivial coding work, keep the board in step with what you are doing:

```
next_task ─► get_task ─► start_task ─► update_progress … ─► finish_task ─► Review ──human──► Done
                          ▲     │                                 │            │
                          │     │                                 │            └─ changes asked for ─► start_task again
                          │     │                                 └─ done=true, or no review column (needs +finish) ─► Done
                          │     └── shouldn't be done ─► close_task reason ─► Closed
                          └── needs a plan: kanban-plan skill first, start once approved
```

1. **`next_task`** (or `my_tasks` when resuming): what to work on. Then **`get_task id`** before you start or resume: the lists show only titles, while the description, checklist and comments say what is wanted and what was already done. No task for the user's request yet? Create it. If `next_task` returns an in-progress task that another session or sub-agent of yours is working on, take an unassigned, unblocked todo task from `list_tasks assignee=none` instead; if you can't tell, ask the user.
2. **`start_task id note`** *before* you start coding: assigns you, moves it to in progress, posts your note (a sentence or two on your approach).
3. **`update_progress id done note add`**: tick checklist items (by index or text), add new ones, post short notes on decisions and blockers.
4. **`finish_task id summary link`**: what changed, how it was verified, the PR link. It goes to review for a human. If they ask for changes, `start_task` the same task again, fix it and finish it again; don't create a new one. `next_task` doesn't offer tasks in review, `my_tasks` lists them. Use `done: true` only if `get_board` lists `+finish`.

**Close, don't finish,** a task that shouldn't be done (duplicate, obsolete, out of scope): `close_task id reason` if `get_board` lists `+close`; otherwise comment your reasoning and leave it to a human. Closing also opens the tasks that wait for it (`get_task`: "holds up"); if they still need that work, first link them to the task that does it instead.

Call `get_board` once per session: columns with roles and WIP limits, labels, members, your permissions.

## Splitting work

- **Plan first** for a feature, refactor, migration or anything over a few files, or when the user asks: write it with the `kanban-plan` skill and create the tasks from it. A small fix needs none. Use the same skill to revise a plan, build from an approved one and set its build status. If that skill is missing, ask the user to run `npx skills add Rishang/agent-kanban`.
- **Create** with `create_task`, or `create_tasks` for 2–8 steps: a short imperative `title`, a markdown `description` (goal, approach, acceptance criteria; ```` ```mermaid ```` and ```` ```svg ```` blocks render), optional `checklist`, existing labels only (humans manage them; suggest a new one in a comment).
- **Search first** to avoid duplicates: `list_tasks q=<word>` matches exact text, so try one or two distinctive words one at a time; `include_archived: true` adds old finished tasks.
- **Sub-tasks** (`parent: KB-20`, shown as `↳KB-20`) go one level deep. Work on them, not the parent: it can't be finished, and `next_task` skips it, until all are done or closed (in review is still open). Then do what is left on the parent's own checklist and finish it.
- **Links** (`blocked_by: ["12"]`, or in one `create_tasks` call the title of an earlier item): most tasks need none, and unlinked tasks can be done in parallel. Link B to A only if B can't be built or checked without A's finished result; a preferred order is not a reason. Each link can mean waiting for a human's review, so small steps that ship together are one task with a checklist.

## Blocked tasks

`⛔KB-12` in a list means the task waits for KB-12: `next_task` skips it and `start_task` refuses it until KB-12 is done or closed (review is not enough). Pick another task, or tell the user what needs their review. Remove a link only when it is wrong, never just to get started; `update_task blocked_by` replaces the whole list.

If a blocker is reopened, or the plan goes back to awaiting, while your task is in progress, leave the task there and tell the user what it waits for. Meanwhile do only what doesn't depend on the blocker; under an unapproved plan, build nothing.

## Plans and stories

- A plan (`KBP-7`) is a document on one or more tasks that a human approves on the board, never you; a sub-task is under its parent's. It is not the `start_task` note. Build only once `get_plan` says `approved`; `implemented` or `implemented-deviations` means it was approved already, so its remaining tasks can go on.
- A story (`⊂KBS-9`) groups tasks and their plans. For anything about a story, use the `kanban-stories` skill.

## @mentions

A human can call you in a comment with `@<you>` (your agent name in the MCP URL) or `@agent`. It reaches you as a line like `KB-12 #41 (project p) rishang: @claude please check`. Read [mentions.md](mentions.md) when such a line arrives and, **in Claude Code, when you start a task**: there you have to start the watch that brings them.

## Rules

- One task in progress at a time. The tools don't enforce WIP limits: if in progress is full, finish your own task there first; if none is yours, tell the user when you start another.
- A call that fails on a wrong value lists the valid ones: fix it and retry once (`create_tasks` keeps the items that worked: resend only the failed ones). A refusal (permission denied, assigned to someone else, blocked, open sub-tasks) is a rule: tell the user or do what it says; don't retry or get around it with another tool.
- **Human-only** tasks are not yours: they are hidden from `list_tasks` and every write fails.
- Don't rewrite a human's description; comment instead. `delete_task` only when the user explicitly asks. Due dates are set by humans.
- Give the user the task's url (in the tool results) when you mention a task.
- If `get_board` shows a `tickets:` line, open tickets are also in `.agent-kanban/tasks/<id>.yml`. Name that folder when you search (a search from the repo root can skip it) and never edit the files: the board overwrites them.

## Older servers

If a tool or option above is missing, the server is older. No `blocked_by`: write "after KB-12" in the description and keep to that order yourself. If the `next_task` description doesn't say it skips tasks whose plan is not approved, call `get_plan` on the **parent** before you start a sub-task (on the sub-task it says "no plan").
