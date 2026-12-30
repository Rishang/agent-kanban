---
name: kanban-plan
description: Write the implementation plan for a coding task as markdown/MDX, attach it to its task (or the several tasks it covers) on the agent-kanban board with set_plan, and wait for a human to approve it on the board before writing code. Use when the user is about to start a feature, refactor, migration, larger bug fix, or a new service, project or system design, and wants a plan, spec, design or architecture first, or says "plan this out", "spec before we code", "plan first", "design this", "don't start coding yet". Works with the kanban skill; not for non-software plans.
---

# Kanban plans: approve before building

For a feature, refactor, migration or any change the user would want to see before code is written ("plan this", "spec first", or more than a few files), attach an implementation plan to the task and get it approved on the board. Plans are markdown or MDX; the board renders mermaid and code blocks, numbers each version and shows the status on the card. It stores only the latest text, so the plan keeps its own history in a `## Changelog` section.

**Who writes what.** The plan's *content* is a file you write with your own tools; its *state* (status, approval, version) belongs to the board and changes only through MCP. `get_board` tells you where plans live:

- `plans: repo files in .agent-kanban/plans/` → the `.mdx` in the repo is the spec, synced both ways. Edit it directly; the board picks up every change as a new version. Call `set_plan id path=…` to link a new file to its task, and again after each edit: it checks the plan's diagrams. Never send `body=`, and never edit the front matter `status:` line: the board writes it.
- `plans: on the board` → write the file anywhere (`.agent-kanban/plans/` is a good home) and send it with `set_plan id path=…` after every revision; the board keeps its own copy.

1. **Investigate** the code and earlier plans: `list_plans q=<topic>` (BM25-ranked, with each plan's one-line description) or `list_plans regex=…` finds related or superseded plans. Note real paths, symbols and consumers of anything you change. For anything outside the repo (a library, a service, an API), read its current docs instead of recalling them, and note the version you checked and what you could not confirm. Ask the user at most two questions, only ones that change the plan's shape; everything else becomes a stated assumption.
2. **Write** the plan. A task has at most one plan; a plan covers one task or several (see **One plan or several** below). If the work has no task yet, create it first (`list_tasks q=…` to check, then `create_task`); a plan always hangs off at least one task. Write `.agent-kanban/plans/<task-id>-<kebab-title>.mdx` using the outline below, then `set_plan id path=.agent-kanban/plans/…` (`body=` only if you can't write files); add `tasks=["13","14"]` when it covers more tasks. The plan gets its own id, like `KBP-7`, and becomes a version with status `awaiting`.
3. **Add the tasks now, before asking for review**, so the human sees the work they are approving. Turn the plan's `Breakdown:` line into board items: one sub-task per listed step (`create_tasks` with `parent=<task>`, title = the step's title, description = the step's text), the other steps as checklist items (`update_progress id add=[…]`). Link sub-tasks that must be done in order with `blocked_by` (an earlier item's title works in the same call), if `create_tasks` accepts it; otherwise state the order in their descriptions. Don't start any of them yet.
   - Checklist only: when the task is itself a sub-task (it can't have its own), and for a small fix, which has no `Breakdown:` line (list the fix and its test).
   - A plan that covers several tasks: those tasks are the list; add steps only where one needs them.
   - **Older server:** if the `next_task` description doesn't say it skips tasks whose plan is not approved, `next_task` would hand sub-tasks out too early. Put every step on the checklist for now, and create the sub-tasks once the plan is approved.
4. **Ask for review:** give the user the task url, a three-line summary (goal, approach, biggest risk) and the task list (ids and titles, or the checklist). Don't paste the plan.

```
write ─► set_plan ─► add tasks ─► awaiting ──human clicks Approve──► approved ─► build ─► implemented
                                    ▲   │                               │          │
                                    └───┴─ revise: content change, ◄────┘          └ departure ─► deviation log row
                                           new version, tasks updated,                 + status= in the same call ─► implemented-deviations
                                           awaiting again
draft: not ready for review (you or the human set it). superseded: replaced by a new plan.
```

5. **Wait.** Build nothing until `get_plan` says `approved`; only a human sets it, with Approve on the board (a human's edit there is a new version, awaiting again). When the user replies in chat, call `get_plan` again: they may have edited it, set it back to `draft`, or commented on the task (`get_task`) or on passages. Approved in chat but not on the board? Ask them to click Approve. While you wait, start the task's comment watch where your harness and release support it (kanban skill, **@mentions wake you**) if it isn't running, so a reviewer's `@<you>` comment wakes you to answer or revise.
6. **Revise** by editing the file (board mode: `set_plan path=` again). Before your first revision read [revising.md](revising.md): from version 2 the plan needs a `## Changelog` line per version, and each passage comment `get_plan` lists needs a reply. If the steps changed, bring the tasks in step in the same go: rename or add sub-tasks, and replace the checklist with `update_task`. A sub-task that is no longer needed: `close_task` if you have `+close`, otherwise ask the user to delete it.
7. **Build** the tasks from step 3. If there are none (an older plan), add them first. On a departure, add a deviation log row and right away call `set_plan id path=… status=implemented-deviations`: a build status sent with the change keeps the approval.
8. **Finish:** `set_plan id status=implemented` (or `implemented-deviations`), then `finish_task`. When the plan covers several tasks, finish each task as its part is done and set the build status once, with the last one. A never-approved plan can't be marked implemented. Mark a replaced plan `superseded`. Do the same with one the user rejects: `next_task` then skips its tasks (on an older server, see step 3, it doesn't: ask the user to delete the sub-tasks). Removing a plan (`body=""`) can also delete its sub-tasks nobody has started, so do that only when the user asks.

If `set_plan` says the file changed in the repo, re-read the file and redo your edit.

## One plan or several

A shared plan has one text, one version, one approval and one set of comments: a revision sends it back to `awaiting` for every task on it.

- **One plan, several tasks:** the tasks carry out one design and make sense only together (API + UI + migration of one feature), so a reviewer wants to approve it once. Attach it once and name the rest: `set_plan id=12 path=… tasks=["13","14"]`. Say in the steps which task does what.
- **Separate plans:** the tasks could be approved, changed or dropped on their own, even when they are in the same story. One plan each.
- **Sub-tasks** need nothing: a sub-task without its own plan is under its parent's, and `get_plan` on it shows that one. Don't attach the parent's plan to them.

Never copy a plan to a second task or send the same file for it as a new plan: two copies are approved and revised apart. To add a task later, `set_plan id=KBP-7 tasks=["15"]`; it is refused if that task has a plan already (`set_plan id=15 body=""` takes it off that one; if it is the only task there, that deletes the old plan and may delete its sub-tasks nobody has started, so ask the user first). `body=""` with a task's id takes only that task off a shared plan; with the plan's id it removes the plan from all of them. If `set_plan` has no `tasks` option, the server is older: put the plan on one task (the parent, if there is one) and link to it from the others' descriptions.

Outline (drop sections that don't earn their place, except the TL;DR and, from version 2, the Changelog; keep the headings so reviewers can scan). The board's plan reader shows it like an html-plan-report page: plans rail, the plan, and an "On this page" rail built from the `##` headings.

````mdx
---
status: awaiting
---
# <Task title, as a plain-language goal>

<!-- The first paragraph is the lede: one or two sentences on what this gets the user. -->
Get … so that …

<Stats>
<Stat label="Overall size" value="M" note="5 steps" />
<Stat label="Files" value="7" note="2 new, 5 edited" />
<Stat label="Risk" value="Low" note="read path only" />
<Stat label="Breaking change" value="No" note="same API" />
</Stats>

<Decisions>
## Decisions for you

<Decision id="D1" title="Where do offline edits live?">
<Option label="SQLite queue" recommended>Survives restarts; one new dependency.</Option>
<Option label="AsyncStorage">Pick this if: edits stay small and rare.</Option>
</Decision>
</Decisions>

## Recommendation
<!-- 2–4 sentences: what to build and the biggest risk. -->

## Goal and non-goals

## Current state
<!-- How it works today with real paths; numbered findings marked (verified) or (inferred). -->

## Proposed approach
<!-- The approach, then the options you rejected as a table: what was rejected, why, and the condition that would bring it back. -->
| Need | Choice | Rejected | Add the rejected option when |
<Callout kind="weak" title="Weakest part of this plan:">…</Callout>

## Architecture
<!-- When the change spans more than one process, service or store: flowchart with a subgraph per group, then a table of each component, whether it holds state, and why (see diagrams.md). -->

## Flow
<!-- When the change adds or reorders calls, approvals or a lifecycle: sequenceDiagram or stateDiagram-v2 (see diagrams.md). -->

## Data model
<!-- When the change touches stored data or shared types: erDiagram or classDiagram, new fields marked (see diagrams.md). -->

## Implementation steps
<Steps>
<Step id="S1" size="S" title="Imperative step title">What changes, files, and how to verify it.</Step>
<Step id="S2" size="M" title="…">…</Step>
</Steps>

<!-- A step is a sub-task when it ships on its own (own PR or commit), another agent or person could take it
     or run it in parallel, it spans sessions, or it has its own acceptance check worth a Review. Otherwise it is
     a checklist item: an ordered part of one change shipped together. Three or fewer small steps: checklist. -->
Breakdown: checklist (one PR) | sub-tasks S1, S3 (ship separately); checklist S2

## File change map
| File | Change | Step |

## Key changes
<!-- Contract changes: APIs, schema/migrations, shared types, config/env, CLI flags, and implicit contracts (log formats, error strings, ordering). Signatures, not bodies. -->

## Testing and verification
<!-- Each test names the step IDs it proves; every step appears. -->

## Risks and mitigations
| Risk | Likelihood | Impact | Steps |
|---|---|---|---|
| … | <Badge kind="ok">Low</Badge> | <Badge kind="warn">Medium</Badge> | S1 |

## Assumptions and open questions

## TL;DR
<!-- The plan as it stands now, for a reader who skips everything above: 3–6 short bullets, plain words, no history.
     What gets built, each decision as decided (or "D2 open"), the main risk, what's out of scope. Rewrite it every version. -->
- **Building:** …
- **Decided:** D1 SQLite queue; D2 open
- **Watch out:** …
- **Not doing:** …

## Changelog
<!-- From version 2: one line per version, newest first, append only. -->

## Deviation log
<!-- Added once building starts: what changed, why, which step. -->
````

**Components** the board renders (anything else in JSX is dropped; `import`/`export` lines and front matter are stripped):

| Component | Use |
|---|---|
| `<Stats>` with `<Stat label value note />` | The size/files/risk strip under the lede |
| `<Decisions>`, `<Decision id title decided?>`, `<Option label recommended?>` | The decisions card. Your pick first, with `recommended`; once the user picks, add `decided="Skip. Keep the default…"` |
| `<Callout kind title>` | `kind`: `changed` (what changed since the last version), `weak` (weakest part), `risk`, `ok`, `info` |
| `<Steps>` with `<Step id size title>` | Numbered implementation steps with S/M/L sizes |
| `<Badge kind>` | Inline `ok`, `warn`, `risk` or `info` pill, e.g. likelihood and impact |

Keep a blank line between a component's opening tag and any markdown block inside it.

**Decisions:** zero to four (more means split the task), each with 2–4 options, your pick first with `recommended`. Alternatives say "Pick this if: …". The user answers on the board (comment or edit), not in the terminal; record the answer with `decided=` as a new version.

**Small fixes** (about three files, no real design choice): keep only the lede, current vs expected behaviour, the fix as a ```` ```diff ````, tests (including unchanged behaviour), risks, the TL;DR and, once revised, the Changelog. **Optional sections** when they earn their place: Phases, Rollout and rollback (migrations, flags, anything a revert won't undo), and Sources, which is required as soon as the plan relies on anything outside the repo (link, version checked).

**System designs** (a new service or project, or a change across several modules): the outline above is shaped for editing existing code. Read [system-design.md](system-design.md) first; it adds requirement coverage, a scope map, a required architecture section, a section per module, a file tree and phases.

**Diagrams:** before writing the approach, read [diagrams.md](diagrams.md) in this skill's folder and run its coverage check: it lists the areas a change can touch (architecture, calls over time, lifecycle, stored data, types, module logic, overall scope), the mermaid type for each and the section it goes in. Draw one diagram per touched area and none for the rest, so a small fix has none and a system design has one per area. Mark what is new, keep labels short, and say in one line under each what to look at. `set_plan` refuses a plan whose diagrams won't render and returns style advice with the saved version; fix what it lists.

**HTML instead of MDX:** only if the user asks for HTML pages and the html-plan-report skill is installed; then follow [html-plans.md](html-plans.md).

Write real paths and plain words, say which claims you verified, and include at least one risk the user wouldn't have thought of. Before asking for review, check that every decision is a real judgment call, every area the change touches has its diagram (and no untouched area has one), every rejected option says when it would come back, non-goals are things someone might reasonably expect, steps are small enough to verify one at a time, and Key changes match the size of the change (signatures for a module; an impact map and at most three risky snippets for 15+ files).
