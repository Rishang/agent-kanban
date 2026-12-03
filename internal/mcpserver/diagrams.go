package mcpserver

import (
	"fmt"
	"regexp"
	"strings"
)

// DiagramInput is validate_diagram's input: a mermaid source, or a task whose plan holds mermaid blocks.
type DiagramInput struct {
	Source string `json:"source,omitempty" jsonschema:"mermaid source to check (without the code fence)"`
	ID     string `json:"id,omitempty" jsonschema:"or a task id: checks every mermaid block in its plan"`
}

var (
	mermaidFenceRe = regexp.MustCompile("(?s)```mermaid[ \t]*\n(.*?)```")
	flowNodeRe     = regexp.MustCompile(`\b([A-Za-z_]\w*)\s*(?:\[|\(|\{|-->|---|-\.|==>)`)
	flowLabelRe    = regexp.MustCompile(`\w\s*(?:\[\[|\[|\(\(|\(|\{)([^"\]\)\}]*)[\]\)\}]`)
	erRelRe        = regexp.MustCompile(`^\s*\w+\s+[|}o]{1,2}(?:--|\.\.)[|{o]{1,2}\s+\w+\s*:\s*\S`)
	diagramTypes   = []string{"flowchart", "graph", "sequenceDiagram", "stateDiagram-v2", "stateDiagram", "erDiagram", "classDiagram", "mindmap"}
	flowDirRe      = regexp.MustCompile(`^(?:flowchart|graph)\s+(?:TB|TD|BT|LR|RL)\b`)
)

// checkDiagram lints one mermaid source against diagrams.md and the mistakes that break the board's renderer.
// ponytail: heuristics, not mermaid's parser (that is JS, in the browser); a clean result means "no known problem".
// A real parse needs node + mermaid, or a browser round-trip.
func checkDiagram(src string) (problems []string) {
	var lines []string
	for _, l := range strings.Split(src, "\n") {
		if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "%%") || strings.HasPrefix(t, "%%{") {
			lines = append(lines, t)
		}
	}
	if len(lines) == 0 {
		return []string{"empty diagram"}
	}
	add := func(f string, a ...any) { problems = append(problems, fmt.Sprintf(f, a...)) }
	kind := ""
	for _, t := range diagramTypes {
		if strings.HasPrefix(lines[0], t) {
			kind = t
			break
		}
	}
	if kind == "" {
		add("first line %q is not a diagram type: use flowchart, sequenceDiagram, stateDiagram-v2, erDiagram, classDiagram or mindmap", lines[0])
		return
	}
	if kind == "graph" {
		add("use flowchart instead of graph")
	}
	if (kind == "flowchart" || kind == "graph") && !flowDirRe.MatchString(lines[0]) {
		add("flowchart needs a direction: flowchart LR (or TD)")
	}
	nodes := map[string]bool{}
	braces := 0
	for i, l := range lines {
		n := i + 1
		if strings.HasPrefix(l, "%%{") {
			add("line %d: no %%{init}%% themes or colours; the board styles diagrams itself", n)
		}
		if strings.Count(l, `"`)%2 == 1 {
			add("line %d: unbalanced quote: %s", n, l)
		}
		switch kind {
		case "flowchart", "graph":
			if strings.HasPrefix(l, "classDef ") || strings.HasPrefix(l, "class ") || strings.HasPrefix(l, "style ") || i == 0 {
				continue
			}
			if !strings.HasPrefix(l, "subgraph ") { // a subgraph is a group, not a node: it doesn't count toward the size limit
				for _, m := range flowNodeRe.FindAllStringSubmatch(l, -1) {
					nodes[m[1]] = true
				}
			}
			for _, m := range flowLabelRe.FindAllStringSubmatch(l, -1) {
				if strings.ContainsAny(m[1], "(){}[]") {
					add(`line %d: quote labels with punctuation: A["..."]`, n)
					break
				}
			}
		case "erDiagram":
			if strings.Contains(l, "--") || strings.Contains(l, "..") { // a relation: its o{ and }o are cardinality, not blocks
				if !erRelRe.MatchString(l) {
					add("line %d: relation should read A ||--o{ B : label", n)
				}
			} else {
				braces += strings.Count(l, "{") - strings.Count(l, "}")
			}
		case "classDiagram":
			braces += strings.Count(l, "{") - strings.Count(l, "}")
		}
	}
	if braces != 0 {
		add("unbalanced { }")
	}
	if len(nodes) > 15 {
		add("%d nodes: split it, over about 15 is hard to read", len(nodes))
	}
	return
}

func validateDiagrams(md string, single bool) string {
	blocks := []string{md}
	if !single {
		blocks = nil
		for _, m := range mermaidFenceRe.FindAllStringSubmatch(md, -1) {
			blocks = append(blocks, m[1])
		}
		if len(blocks) == 0 {
			return "no mermaid blocks found"
		}
	}
	var o strings.Builder
	bad := 0
	for i, b := range blocks {
		if p := checkDiagram(b); len(p) > 0 {
			bad++
			fmt.Fprintf(&o, "diagram %d:\n  - %s\n", i+1, strings.Join(p, "\n  - "))
		}
	}
	if bad == 0 {
		return fmt.Sprintf("%d diagram(s): no known problems (heuristic check, not a full mermaid parse)", len(blocks))
	}
	return o.String() + "fix these, then validate again"
}
