package validators

import (
	"strings"
	"testing"
)

func TestCheckDiagram(t *testing.T) {
	clean := []string{
		"flowchart LR\n  A[ticket] --> B{files on?}\n  B -->|yes| D[\"write id.yml\"]:::new\n  classDef new stroke-dasharray: 4 3",
		"sequenceDiagram\n  U->>B: approve\n  Note over B: ok",
		"stateDiagram-v2\n  [*] --> a\n  a --> [*]",
		"erDiagram\n  TASKS ||--o{ COMMENTS : has\n  TASKS {\n    text id PK\n  }",
		"classDiagram\n  class A {\n    +Save() error\n  }",
		"mindmap\n  root((Harness))\n    Events\n      Alerts\n    Agents",
		// node shapes and brackets inside a quoted label are not unquoted punctuation
		"flowchart LR\n  DB[(Postgres)] --> S([stadium]) --> H{{hex}} --> C(((x))) --> Q[\"call g(h(x))\"] -->|run f(x)| E[[sub]]",
		// subgraphs group nodes; they don't count toward the 15-node limit
		"flowchart LR\n  subgraph S1[\"stateless\"]\n    A1 --> A2 --> A3 --> A4 --> A5 --> A6 --> A7\n  end\n  subgraph S2[\"stateful\"]\n    B1 --> B2 --> B3 --> B4 --> B5 --> B6 --> B7\n  end\n  A7 --> B1",
	}
	for _, g := range clean {
		if e, w := CheckDiagram(g); len(e)+len(w) > 0 {
			t.Errorf("%q flagged: %v %v", g, e, w)
		}
	}
	for src, want := range map[string]string{ // breaks rendering: refused
		"wat\n  a: 1":                         "not a mermaid diagram type",
		"flowchart LR\n  A[write (id)] --> B": "quote labels",
		"flowchart LR\n  A[\"x] --> B":        "unbalanced quote",
		"erDiagram\n  A ||--o{ B has":         "relation",
		"erDiagram\n  A {\n    text id PK":    "unbalanced",
	} {
		if e, _ := CheckDiagram(src); !strings.Contains(strings.Join(e, "|"), want) {
			t.Errorf("%q: want error %q in %q", src, want, e)
		}
	}
	for src, want := range map[string]string{ // renders: advice only
		"flowchart\n  A --> B":                    "direction",
		"graph TD\n  A --> B":                     "instead of graph",
		"%%{init: {}}%%\nflowchart LR\n  A --> B": "init",
		"pie\n  \"a\": 1":                         "outside",
		"zenuml\n  A.b()":                         "outside",
		"sequenceDiagram\n  A->>B: 5\" screen":    "unbalanced quote",
	} {
		if e, w := CheckDiagram(src); len(e) > 0 || !strings.Contains(strings.Join(w, "|"), want) {
			t.Errorf("%q: want only warning %q, got %q %q", src, want, e, w)
		}
	}
	if e, _ := DiagramProblems("# P\r\n\r\n~~~mermaid\r\nflowchart LR\r\n  A[x (y)] --> B\r\n~~~\r\n"); e == "" {
		t.Error("CRLF ~~~ fence not linted")
	}
}
