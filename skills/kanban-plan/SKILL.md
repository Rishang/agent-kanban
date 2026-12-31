---
name: kanban-plan
description: Write, revise and build from the implementation plan of a coding task on the agent-kanban board. The plan is markdown/MDX, attached with set_plan to its task (or the several tasks it covers), and a human approves it on the board before any code is written. Use when the user is about to start a feature, refactor, migration, larger bug fix, or a new service, project or system design, and wants a plan, spec, design or architecture first, or says "plan this out", "spec before we code", "plan first", "design this", "don't start coding yet"; and when a plan like KBP-7 was approved or commented on, or is to be revised, built or marked implemented. Needs the agent-kanban MCP server; works with the kanban skill; not for non-software plans.
---

# Kanban plans: approve before building

Attach an implementation plan (markdown or MDX) to the task and get it approved on the board before you write code. Picking up an existing plan? Call `get_plan` and go to step 5, 6 or 7.

**Who writes what.** The plan's *content* is a file you write; its *state* (status, approval, version) belongs to the board and changes only through MCP. `get_board` tells you where plans live:

- `plans: repo files in .agent-kanban/plans/` → the `.mdx` in the repo is the spec, synced both ways. Never send `body=`, and never edit the front matter `status:` line: the board writes it.
- `plans: on the board` (or `plans and tickets: on the board`) → write the file anywhere (`.agent-kanban/plans/` is a good home); the board keeps its own copy, and a human's edits there don't reach your file.

Either way, call `set_plan id path=…` after every edit: it saves the version and checks the diagrams. The path is read from the project's own folder, so in another worktree or clone, write the plan file there and not in your copy.

## Steps

1. **Investigate** the code and earlier plans: `list_plans q=<topic>` or `regex=…` finds related or superseded ones. Note real paths, symbols and consumers of anything you change. For anything outside the repo (a library, a service, an API), read its current docs instead of recalling them, and note the version you checked and what you could not confirm. Ask the user at most two questions, only ones that change the plan's shape; everything else becomes a stated assumption.
2. **Write** the plan with [outline.md](outline.md). A plan hangs off at least one task: if the work has none, create it first (`list_tasks q=…` to check, then `create_task`). Write `.agent-kanban/plans/<task-id>-<kebab-title>.mdx`, then `set_plan id path=…` (`body=` only if you can't write files); add `tasks=["13","14"]` when it covers more tasks. It gets its own id, like `KBP-7`, and status `awaiting`.
   - **Diagrams:** unless this is a small fix, read [diagrams.md](diagrams.md) before writing the approach and run its coverage check: one diagram per area the change touches, none for the rest. If `set_plan` refuses a diagram or returns style advice, fix what it lists.
   - **System design** (a new service or project, or a change across several modules): read [system-design.md](system-design.md) first; it changes the outline.
   - **HTML instead of MDX:** only if the user asks for HTML pages and the html-plan-report skill is installed; then follow [html-plans.md](html-plans.md).
3. **Add the tasks now, before asking for review**, so the human sees the work they are approving. Turn the plan's `Breakdown:` line into board items: one sub-task per listed step (`create_tasks` with `parent=<task>`, title = the step's title, description = the step's text), the other steps as checklist items on the task (`update_progress id add=[…]`). Link what the plan marks `after`. Don't start any of them yet.
   - A small fix: the fix and its test as checklist items.
   - A plan that covers several tasks: those tasks are the list; add steps only where one needs them.
   - **Older server:** if the `next_task` description doesn't say it skips tasks whose plan is not approved, it would hand sub-tasks out too early. Put every step on the checklist for now, and create the sub-tasks once the plan is approved.
4. **Ask for review:** run the check at the end of this file, then give the user the task url, a three-line summary (goal, approach, biggest risk) and the task list (ids and titles, or the checklist). Don't paste the plan. Ask them to click Approve on the board and then tell you here: approving does not wake you.

```
write ─► set_plan ─► add tasks ─► awaiting ──human clicks Approve──► approved ─► build ─► implemented
                                    ▲   │                               │          │
                                    └───┴─ revise: content change, ◄────┘          └ departure ─► deviation log row
                                           new version, tasks updated,                 + status= in the same call ─► implemented-deviations
                                           awaiting again
draft: not ready for review (you or the human set it). superseded: replaced by another task's plan, or dropped.
```

5. **Wait.** Build nothing until `get_plan` says `approved`; only a human sets it. When the user replies in chat, call `get_plan` again: they may have edited the plan (a new version, awaiting again), set it back to `draft`, or commented on the task (`get_task`) or on passages. Approved in chat but not on the board? Ask them to click Approve. In Claude Code, start the task's comment watch (kanban skill, `mentions.md`) if it isn't running, so a reviewer's `@<you>` comment wakes you.
   - The user answers decisions on the board (comment or edit). Record the answer with `decided=` as a new version, unless the plan is already approved: an edit would drop the approval. Then build what they picked (your recommended option if they didn't say) and note it with `update_progress note=`. If they picked an option that changes the steps, revise and ask them to approve that version.
6. **Revise.** Read [revising.md](revising.md) first: it covers the Changelog, replies to comments, and bringing tasks and links in step. Start from the board's text: call `get_plan` and copy any human edits into your file before you change it, since when plans live on the board `set_plan path=` overwrites them without a warning. If the reply says the plan is still `draft` or `superseded`, follow with `set_plan id status=awaiting`: it can't be approved otherwise.
7. **Build** the tasks from step 3 one at a time, as in the kanban skill: `start_task` before you code, `update_progress` to tick items, `finish_task` on each sub-task when it is done. If there are none (an older plan), add them first. A plan with `## Phases`: follow **Building the phases** in [system-design.md](system-design.md) instead.
   - **A small departure** (same goal, decisions and contracts): add a deviation log row and a Changelog line, update the TL;DR and any task it affects, and right away call `set_plan id path=… status=implemented-deviations`. A build status sent with the change keeps the approval.
   - **A bigger one** (it reverses a decision, or changes the scope or a contract): stop building and revise, so it is approved again.
8. **Finish:** once everything is built, `set_plan id status=implemented` (or `implemented-deviations`), then `finish_task`.
   - A task with sub-tasks can be finished only when they are all done or closed, and Review is not enough: tell the user which ones wait for their review and stop; finish the parent after that. Never close finished work to get past this.
   - When the plan covers several tasks, finish each as its part is done and set the build status once, with the last one.
   - A never-approved plan can't be marked implemented.

**Rejected or replaced.** If the user rejects only the approach, revise the same plan and move the old approach to the rejected options. If they drop the work, or another task's plan replaces this one, set it `superseded` (`next_task` then skips its tasks), and `close_task` the sub-tasks you added if you have `+close`, otherwise ask the user to close or delete them. A new plan for the same task is just its next version: don't mark that `superseded`. Remove a plan (`body=""`) only when the user asks: it can also delete its sub-tasks nobody has started.

If `set_plan` says the file changed in the repo, re-read the file and redo your edit.

## One plan or several

A task has at most one plan. A shared plan has one text, one version, one approval and one set of comments: a revision sends it back to `awaiting` for every task on it.

- **New work:** one task with its plan, split into sub-tasks. A sub-task without its own plan is under its parent's, so don't attach the parent's plan to it.
- **One plan, several tasks:** the tasks are on the board already, or the user wants them separate, and they carry out one design that a reviewer wants to approve once. Attach it once and name the rest: `set_plan id=12 path=… tasks=["13","14"]`. Say in the steps which task does what.
- **Separate plans:** the tasks could be approved, changed or dropped on their own, even when they are in the same story.

Never copy a plan to a second task: two copies are approved and revised apart. To add a task to a plan later, or take one off, read revising.md, **Tasks on a shared plan**, first. If `set_plan` has no `tasks` option, the server is older: put the plan on one task (the parent, if there is one) and link to it from the others.

## Splitting and linking

Decide this while writing the plan, so the reviewer approves the order too. The `Breakdown:` line names what waits for what: `S3 (after S1)`.

- **Sub-task or checklist item.** A step is a sub-task when it ships on its own (its own PR), another agent or person can take it, it spans sessions, or it needs its own Review. Otherwise it is a checklist item: an ordered part of one change shipped together. Three or fewer small steps, or a plan for a task that is itself a sub-task: checklist only.
- **Split by result, not by layer.** Prefer sub-tasks that each work and can be checked on their own over "database, then API, then UI", where everything waits in line.
- **Link only when needed,** also between tasks that share a plan. B waits for A only if B can't be built or checked without A's finished result; a preferred order, the same story or the same plan is not a reason. If B only calls an interface the plan fixes (a response shape) and can be tested with a stub, don't link: give B a checklist item to check it against the real A. Unlinked tasks can be done in parallel.
- **Keep chains short.** A blocked task opens only when its blocker is done or closed, and Review is not enough, so each link can mean waiting for a human.
- **A link joins tasks, not checklist items.** If a sub-task needs a step, make that step a sub-task too. Never link a sub-task to its own parent: the parent already waits for it.

Set links with `blocked_by`: ids, or in one `create_tasks` call the title of an earlier item; for tasks that exist already, `update_task id blocked_by=["12"]` (it replaces the whole list). If the tools have no `blocked_by`, the server is older: write "after KB-12" in the description of a task you create, or in a comment on one a human wrote.

## Check before asking for review

- Paths are real, words are plain, and claims say whether you verified them.
- Every decision is a real judgment call; every rejected option says when it would come back.
- Every area the change touches has its diagram, and no untouched area has one.
- Non-goals are things someone might reasonably expect; at least one risk is one the user wouldn't have thought of.
- Steps are small enough to verify one at a time, and every link is needed.
- Key changes match the size of the change: signatures for a module; an impact map and at most three risky snippets for 15+ files.
