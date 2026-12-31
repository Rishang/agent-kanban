---
name: kanban-stories
description: Create, read, edit, comment on or delete stories on the agent-kanban board (a story groups tasks and their plans). Use only when the user asks about a story on the board or names a story id like KBS-9, e.g. to create, show, edit, close or delete it, see what is left in it, split it into tasks, answer its comments, or put tasks in or take them out. Not for ordinary task work (kanban skill), writing a plan (kanban-plan skill) or user stories in a document.
---

# Stories on the kanban board

A **story** is a larger piece of work on the board: it groups tasks, and with them their plans. Stories are optional: a task, and its plan, need not be in one. A story holds any number of tasks, including none, and shows their plans; a plan shared by several of its tasks counts once. Tasks still move through the columns; a story is not a card in them (the board has a separate Stories view).

A plan attaches to tasks, never to the story itself. To plan a story, use the `kanban-plan` skill on its tasks; if it has none, create them with `story=<id>` first.

Rules the board enforces:
- A task is in at most one story. A **sub-task is always in its parent's story**: moving a parent moves its sub-tasks. To move one sub-task alone it has to leave its parent, so ask the user first: `update_task id parent="" story=<id>` makes it a top-level task, `parent=<task id>` puts it under a task of the other story. Out of its parent it no longer waits for what the parent waits for; if it still should, pass `blocked_by` in the same call with those ids and its own (the list is replaced).
- A story's **status** (`open`, `in-progress`, `done`, `closed`) is set by a human on the board. Never try to set it: asked to close or finish a story, tell the user to pick its status in the Stories view. Its progress (tasks done or closed, plans implemented) follows the tasks by itself.
- Story ids are the project's prefix plus `S` (`KBS-9`; tasks are `KB-12`). They share the task counter, so `9` works too.

## Tools (agent-kanban MCP server)

If you have the board's other tools (`list_tasks`, `create_task`) but not `list_stories`, the server is older than stories (v0.5.0): tell the user to upgrade agent-kanban, and stop. If you have none of them, the kanban MCP server isn't connected: say that instead, and stop.

| Want | Call |
|---|---|
| See the stories | `list_stories`: id, status, title, progress |
| One story | `get_story id`: description, progress, its tasks with each plan's status and version (human-only tasks are hidden), and its comments with ids |
| Create | `list_stories` first to avoid a duplicate, then `create_story title description? labels?` (needs the create permission). A new story is empty |
| Put a task in a story | `update_task id story=<story id>` (moves its sub-tasks too). For new tasks, `story=<id>` on `create_task`; to split a story into tasks, on every item of `create_tasks` |
| Take a task out | `update_task id story=""` (its sub-tasks leave too). One sub-task alone has to leave its parent as well: ask the user first, then `update_task id parent="" story=""` |
| Rename / edit | `update_story id title? description? labels?` (needs the edit permission) |
| Comment | `add_comment id=<story id> text` (needs the comment permission); `reply_to=<#id>` answers a comment |
| Delete | see below |

## Comments on a story

Stories take comments as tasks do. On the board, people select text in a story's description to comment on that passage; `get_story` ends with the open ones, under "Open comments on passages of this description" (`- #41 [Section] "quote", who: text`). If the user only asked to see the story, just report them. When they ask you to edit the story or handle its comments, take each one whose last reply isn't yours (replies are listed under it): change that passage with `update_story` if it needs it (send the whole description), then answer with `add_comment id=<story> reply_to=<#id>` saying what you changed (or why not). Only a person resolves a comment, on the board, so an answered one stays listed.

## Deleting a story

Only when the user explicitly asks: `delete_story id`. The tasks stay on the board, with their plans, and leave the story. The story's own comments are deleted.

Deleting needs the delete permission, which is off by default. If it is refused, tell the user they can delete the story on the board (Stories view, trash icon), or allow agents to in Settings → MCP & skill. A story holding a human-only task can only be deleted by the user on the board, whatever the setting.

Share the story's url (`…/#<project>/stories/<id>`). `create_story`, `get_story` and `add_comment` reply with it; after another call, take it from `get_story`.
