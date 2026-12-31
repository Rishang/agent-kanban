# @mentions on the board

A human can address you in a comment with `@<you>` (your agent name from the MCP URL) or `@agent`, any case.

## When a line arrives

It looks like `KB-12 #41 (project p) rishang: @claude please check`, or `… rishang on "quoted passage": …` when it is on a highlighted passage of a plan or story (that is the passage to change).

1. Is it for you? A line that says `@<you>` is, even on a story or a task you aren't assigned to; if the task is someone else's, answer but don't take it over. Ignore a line that says only `@agent` when you aren't working on that task, one of its sub-tasks, or a task in that story, and lines for a task another session of yours is working on.
2. Read it in place: `get_task`, `get_plan` for a comment on a plan passage, `get_story` when the id is a story's.
3. Do what comment #41 asks, and reply in its thread: `add_comment` with `reply_to: 41`.

## How lines reach you

- **pi, opencode:** by themselves, as a message starting "Board comment for you", when the agent-kanban extension is installed (`extensions/` in the agent-kanban repo). Nothing to start.
- **Claude Code:** when you start a task, run `agent-kanban watch --agent <you> --task KB-12` with the Monitor tool (not background Bash), from the project folder or with `--project <project>`.
  - If the task is in a story or is a sub-task, name the story and the parent too: `--task KB-12,KB-10,KBS-9`. Comments on the parent's plan arrive under the parent.
  - If your MCP URL isn't on `127.0.0.1:7777`, add `--addr host:port`.
  - `--task` keeps another session's tasks from waking you; for another task later, start another watch.
  - Set `timeout_ms` to its maximum. Monitor stops the watch when that time is up: while you still work on the task, start it again and then `get_task` once, since a new watch doesn't report comments made before it started.
  - If `agent-kanban watch` is an unknown command, your release predates it: skip this.
- **Anything else:** nothing wakes you; read comments when the user asks.
