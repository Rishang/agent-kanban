---
name: kanban-stories
description: Create, read, list, update or delete stories on the agent-kanban board (a story groups tasks and their plans). Use only when the user asks to create, show, list, rename, edit or delete a story, or to put tasks in or take them out of a story. Not for ordinary task work (kanban skill) or writing a plan (kanban-plan skill).
---

# Stories on the kanban board

A **story** is a larger piece of work on the board: it groups tasks, and every plan belongs to the story of its task. A story holds any number of tasks and plans, including none. Tasks still move through the columns; a story is not a card in them (the board has a separate Stories view).

Rules the board enforces:
- A task is in at most one story. A **sub-task is always in its parent's story**: moving a parent moves its sub-tasks, and a sub-task can't be moved on its own.
- **Every plan belongs to a story**: `set_plan` refuses a task that isn't in one, and a task with a plan can't leave its story (only move to another).
- A story's **status** (`open`, `in-progress`, `done`, `closed`) is set by a human on the board. Never try to set it; its progress (tasks done, plans implemented) follows the tasks by itself.
- Story ids share the task counter (`KB-9`), so `9` works too. Ask for "story KB-9" to be clear it isn't a task.

## Tools (agent-kanban MCP server)

If your tools don't include `list_stories`, the server is older than stories: tell the user to upgrade agent-kanban, and stop.

| Want | Call |
|---|---|
| See the stories | `list_stories`: id, status, title, progress |
| One story | `get_story id`: description, progress, its tasks with each plan's status and version (human-only tasks are hidden), and its comments with ids |
| Create | `list_stories` first to avoid a duplicate, then `create_story title description? labels?` (needs the create permission). A new story is empty |
| Put a task in a story | `update_task id story=<story id>` (moves its sub-tasks too), or `create_task … story=<id>` for a new task |
| Take a task out | `update_task id story=""` (refused while the task or a sub-task has a plan) |
| Rename / edit | `update_story id title? description? labels?` (needs the edit permission) |
| Comment | `add_comment id=<story id> text` (needs the comment permission); `reply_to=<#id>` answers a comment |
| Delete | see below |

## Comments on a story

Stories take comments as tasks do. On the board, people select text in a story's description to comment on that passage; `get_story` shows each one with its quote (`on the description [Section] "…"`). For each open one, revise the description with `update_story` if it needs a change, then answer with `add_comment id=<story> reply_to=<#id>` saying what you changed (or why not). Only a person resolves a comment, on the board.

## Deleting a story

Only when the user explicitly asks. The tasks stay on the board and leave the story, but **plans of its tasks are deleted with it** (the plan files in `.agent-kanban/plans/` stay in the repo, unlinked). The story's own comments are deleted too.
1. Call `delete_story id` without `confirm`. If its tasks have plans, nothing changes and the reply lists them.
2. Show that list to the user and ask whether to delete those plans too.
3. Only if they agree, call `delete_story id confirm=[…]` with the task ids the reply gave. If a plan was added or removed in between, it is refused with the new list: show that and ask again. A story without plans is deleted by the first call.

Deleting needs the delete permission, which is off by default. A story holding a human-only task is the user's to delete. If either refuses, tell the user they can delete the story on the board (Stories view, trash icon), or allow agents to in Settings → MCP & skill.

Share the story's url from the tool replies (`…/#<project>/stories/<id>`).
