# System-design plans

Read this when the plan is for a new service or project, or a change across several modules. The outline in SKILL.md is shaped for editing existing code; keep its lede, stats, decisions, recommendation, goal and non-goals, risks, TL;DR and changelog, and change the rest as follows.

- Add `## Requirement coverage` after the Recommendation: one row per thing the user asked for, how it is met, and whether you build it or it comes built in. A requirement with no row is a gap; say so.
- Add `## Scope map` (a mindmap) when there are six or more areas.
- `## Architecture` is required, with its stateless/stateful table.
- Give each module that has its own logic a `##` section with its own diagram. Use `##`, not `###`: the "On this page" rail lists only `##` headings.
- Replace the File change map with `## File structure`, a tree in a code block with a one-line purpose per file.
- Replace Implementation steps with `## Phases`, each with a "Done when" a reviewer can check by running something; list the phases as checklist items on the design's task when you attach the plan, so the reviewer sees them. Don't make a task of a phase before its turn: after approval the first phase becomes its own task and plan, and the next one when that is done.
- End Assumptions and open questions with what you could not verify and which phase will settle it.

Run the coverage check in [diagrams.md](diagrams.md) as usual: a system design normally touches most of its rows, so expect an architecture diagram, one flow per trigger or one shared flow with a trigger table, a data model, and one diagram per module.

Section order that reads well: lede and stats, decisions, recommendation, requirement coverage, scope map, architecture, flow, data model, one section per module, proposed approach with the rejected-options table, file structure, phases, risks, assumptions and open questions, sources.
