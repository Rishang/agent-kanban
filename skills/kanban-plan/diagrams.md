# Diagrams in plans

Read this before drawing a diagram in a plan. Pick the mermaid type from **what you need to explain**, not habit: a flowchart is the wrong picture for a schema, a schedule or a trade-off. These six cover plans; they render on the board (mermaid 12), and large diagrams get an expand view.

## Coverage check

After investigating, go down this table once. Draw one diagram for each row the change touches and none for the rows it doesn't. A reviewer should not have to rebuild any touched area in their head from prose.

| The change touches | Use | Put it in |
|---|---|---|
| More than one process, service or store | `flowchart LR` with a `subgraph` per group (stateless, stateful, external) | `## Architecture` |
| Calls between services, agents, people, over time; any human approval | `sequenceDiagram` | `## Flow` |
| A status or lifecycle (plan status, job states) | `stateDiagram-v2` | `## Flow` |
| Tables, columns, relations, stored shapes (JSON, file formats) | `erDiagram` | `## Data model` |
| Types, interfaces and who implements them | `classDiagram` | `## Data model` or Key changes |
| Logic, branches, an intake or pipeline inside one module | `flowchart LR` (`TD` when it is tall and narrow) | `## Flow`, or that module's section |
| Six or more distinct areas (a new system, a broad refactor) | `mindmap` | `## Scope map` |

A row is touched when the change adds to it or alters it, not when the code merely passes through it. A three-file fix usually touches no row, and then the plan has no diagram. If a touched row is clearer as a table or two sentences, write that instead and move on.

Anything else (phases, trade-offs, numbers, choices with their rejected options) is clearer as a table.

## Rules

- One idea per diagram, and only what the change touches. An ER diagram shows the touched entities and their direct neighbours; a sequence shows the participants of this flow, not the whole system. In a system design everything is new, so the architecture diagram shows the whole system once and every other diagram covers one module or one flow.
- Mark what is new or changed: `"new"` on an ER or class field, a `classDef new` on flowchart nodes, `Note over` in a sequence.
- Keep labels to a few words. Long labels wrap into tall boxes; put the detail in the text under the diagram.
- Write one line under each diagram saying what to look at.
- Two small diagrams beat one that needs scrolling. Over about 15 nodes, split it: one overview where each module is a single node, then one diagram per module under its own `##` heading. Subgraphs group nodes and don't count toward the 15.
- Several triggers through the same path (alert, webhook, chat): draw the path once as a sequence and list the triggers in a table under it.
- Leave styling to the board: no `%%{init}%%` themes or colours. The board colours nodes and entities itself, in light and dark.
- Quote labels that contain punctuation, on edges and subgraphs too: `A["write id.yml"]`, `B{"still open?"}`, `-->|"run f(x)"|`, `subgraph S["Store (new)"]`.
- The lint misses these, so check them yourself: no node named `end`, no `;` or `#` in a sequence message, no `{}` inside a class member.
- In an ER diagram use only letters, digits and `_` in entity names (`LINE_ITEM`), and keep `--` and `..` out of field comments: the lint takes them for a relation.

`set_plan` lints every mermaid block. A diagram that won't render (unquoted punctuation in a label, unbalanced quotes or braces, a bad ER relation, an unknown type) gets the plan refused with what to fix; style points from this page come back as advice with the saved version. Fix both. It is a lint, not a full mermaid parse. (A release that still has a `validate_diagram` tool doesn't check in `set_plan`: run that tool on each diagram first.)

## Examples

Short, working starting points. Copy the one you need and change the content.

**Flowchart** (logic and branches)

```mermaid
flowchart LR
  A[ticket change] --> B{files on?}
  B -->|no| C[nothing]
  B -->|yes| D["write id.yml"]:::new
  classDef new stroke-dasharray: 4 3
```

**Architecture** (processes and stores, grouped)

```mermaid
flowchart LR
  subgraph SL["Stateless"]
    API["Ingest API"]
    W["Worker"]:::new
  end
  subgraph SF["Stateful"]
    DB[("Postgres")]
  end
  HOOK["Webhook"] --> API
  API -->|"enqueue"| DB
  W -->|"claim job"| DB
  classDef new stroke-dasharray: 4 3
```

**Sequence** (calls over time)

```mermaid
sequenceDiagram
  participant U as Reviewer
  participant B as Board
  participant A as Agent
  U->>B: approve plan v3
  A->>B: get_plan
  B-->>A: approved
  Note over A: builds from v3
```

**State** (a lifecycle)

```mermaid
stateDiagram-v2
  [*] --> awaiting
  awaiting --> approved: human approves
  awaiting --> draft
  approved --> implemented
  approved --> awaiting: new version
  implemented --> [*]
```

**ER** (tables and stored shapes)

```mermaid
erDiagram
  TASKS ||--o{ COMMENTS : has
  TASKS {
    text id PK
    int plan_updated "new"
  }
  COMMENTS {
    int id PK
    text task_id FK
    text quote "new: passage anchor"
  }
```

**Mindmap** (the areas a large plan covers)

```mermaid
mindmap
  root((Plans))
    Authoring
      MDX file
      Diagrams
    Review
      Approve
      Passage comments
    Storage
      Repo files
      Board copy
```

Plain words only in a mindmap: no brackets, quotes or colons in a node, and no more than three levels.

**Class** (types and interfaces)

```mermaid
classDiagram
  class PlanSink {
    <<interface>>
    +Save(recs) error
    +Remove(rec) error
  }
  PlanSink <|.. supabaseSink
  PlanSink <|.. notionSink : later
```
