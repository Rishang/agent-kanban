# Plan outline and components

Read this when you write a plan. Drop sections that don't earn their place, except the TL;DR and, from version 2, the Changelog; keep the headings so reviewers can scan.

**Small fixes** (about three files, no real design choice): keep only the lede, current vs expected behaviour, the fix as a ```` ```diff ````, tests (including unchanged behaviour), risks, the TL;DR and, once revised, the Changelog. No `Breakdown:` line and no diagrams.

````mdx
---
status: awaiting
---
# <Task title, as a plain-language goal>

<!-- The first paragraph is the lede: one or two sentences on what this gets the user. Keep the blank line below. -->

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

<!-- See "Splitting and linking" in SKILL.md. Use the one form that fits; "(after S1)" is a link and applies only to the item right before it. -->
Breakdown: checklist (one PR) | sub-tasks S1, S2, S3 (after S1); checklist S4 | tasks KB-12, KB-13 (after KB-12)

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

**Optional sections** when they earn their place: Phases, Rollout and rollback (migrations, flags, anything a revert won't undo), and Sources, which is required as soon as the plan relies on anything outside the repo (link, version checked).

**Decisions:** zero to four (more means split the task), each with 2–4 options, your pick first with `recommended`. Alternatives say "Pick this if: …".

**Components** the board renders (anything else in JSX is dropped; `import`/`export` lines and front matter are stripped):

| Component | Use |
|---|---|
| `<Stats>` with `<Stat label value note />` | The size/files/risk strip under the lede |
| `<Decisions>`, `<Decision id title decided?>`, `<Option label recommended?>` | The decisions card. Markdown inside an `<Option>` isn't rendered: write `<code>x</code>`, not backticks. Your pick first, with `recommended`; once the user picks, add `decided="Skip. Keep the default…"` |
| `<Callout kind title>` | `kind`: `changed` (what changed since the last version), `weak` (weakest part), `risk`, `ok`, `info` |
| `<Steps>` with `<Step id size title>` | Numbered implementation steps with S/M/L sizes |
| `<Badge kind>` | Inline `ok`, `warn`, `risk` or `info` pill, e.g. likelihood and impact |

- Keep a blank line between a component's opening tag and any markdown block inside it.
- Never put `>` in an attribute (`title="A -> B"`, `value=">100 ms"`): the board cuts the tag there. Write "A to B", "over 100 ms".
- The board replaces these tags inside code blocks too: leave your project's own `<Badge>`, `<Option>`, `<Step>` or `<Stat>` out of snippets.
