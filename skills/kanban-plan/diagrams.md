# Diagrams in plans

Read this before drawing a diagram in a plan. Use one only when a picture says it faster than prose, and pick the mermaid type from **what you need to explain**, not habit: a flowchart is the wrong picture for a schema, a schedule or a trade-off. These five cover plans; they render on the board (mermaid 12), and large diagrams get an expand view.

## Pick the type

| To explain | Use | Put it in |
|---|---|---|
| Logic, branches, a pipeline | `flowchart LR` (`TD` when it is tall and narrow) | `## Flow` |
| Calls between services, agents, the board, over time | `sequenceDiagram` | `## Flow` |
| A status or lifecycle (plan status, job states) | `stateDiagram-v2` | `## Flow` |
| Tables, columns, relations, stored shapes (JSON, file formats) | `erDiagram` | `## Data model` |
| Types, interfaces and who implements them | `classDiagram` | `## Data model` or Key changes |

Anything else (phases, trade-offs, numbers) is usually clearer as a table.

## Rules

- One idea per diagram, and only what the change touches. An ER diagram shows the touched entities and their direct neighbours; a sequence shows the participants of this flow, not the whole system.
- Mark what is new or changed: `"new"` on an ER or class field, a `classDef new` on flowchart nodes, `Note over` in a sequence.
- Keep labels to a few words. Long labels wrap into tall boxes; put the detail in the text under the diagram.
- Write one line under each diagram saying what to look at.
- Two small diagrams beat one that needs scrolling. Over about 15 nodes, split it.
- Leave styling to the board: no `%%{init}%%` themes or colours. The board colours nodes and entities itself, in light and dark.
- Quote labels that contain punctuation: `A["write id.yml"]`, `B{"still open?"}`.

Before `set_plan`, run `validate_diagram source=<mermaid>` (or `id=<task>` once the plan is attached) and fix what it flags. It is a lint, not a full mermaid parse.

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
