// Package validators lints what agents send before it is saved.
package validators

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	mermaidFenceRe = regexp.MustCompile("(?s)(?:```|~~~)mermaid[ \t]*\r?\n(.*?)(?:```|~~~)")
	quotedRe       = regexp.MustCompile(`"[^"]*"`)
	edgeTextRe     = regexp.MustCompile(`\|[^|]*\|`)
	flowNodeRe     = regexp.MustCompile(`\b([A-Za-z_]\w*)\s*(?:\[|\(|\{|-->|---|-\.|==>)`)
	// a node's label with its shape: [( )] ([ ]) ((( ))) (( )) [[ ]] {{ }} or plain [ ] ( ) { }
	flowLabelRe = regexp.MustCompile(`\w(?:\[\(|\(\[|\(\(\(|\(\(|\[\[|\{\{|\[|\(|\{)(.*?)(?:\)\]|\]\)|\)\)\)|\)\)|\]\]|\}\}|\]|\)|\})`)
	erRelRe     = regexp.MustCompile(`^\s*\w+\s+[|}o]{1,2}(?:--|\.\.)[|{o]{1,2}\s+\w+\s*:\s*\S`)
	guideTypes  = []string{"flowchart", "graph", "sequenceDiagram", "stateDiagram-v2", "stateDiagram", "erDiagram", "classDiagram", "mindmap"}
	otherTypes  = []string{"gantt", "pie", "timeline", "gitGraph", "journey", "quadrantChart", "requirementDiagram", "C4", "zenuml", "sankey", "xychart", "block", "packet", "architecture", "kanban", "radar", "treemap"}
	flowDirRe   = regexp.MustCompile(`^(?:flowchart|graph)\s+(?:TB|TD|BT|LR|RL)\b`)
)

// CheckDiagram lints one mermaid source. errs break rendering on the board; warns are diagrams.md style advice.
// ponytail: heuristics, not mermaid's parser (that is JS, in the browser); a clean result means "no known problem".
func CheckDiagram(src string) (errs, warns []string) {
	bad := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	warn := func(f string, a ...any) { warns = append(warns, fmt.Sprintf(f, a...)) }
	var lines []string
	for _, l := range strings.Split(src, "\n") {
		switch t := strings.TrimSpace(l); {
		case strings.HasPrefix(t, "%%{"):
			warn("no %%{init}%% themes or colours; the board styles diagrams itself")
		case t != "" && !strings.HasPrefix(t, "%%"):
			lines = append(lines, t)
		}
	}
	if len(lines) == 0 {
		return []string{"empty diagram"}, warns
	}
	head, kind := lines[0], ""
	prefix := func(t string) bool { return strings.HasPrefix(head, t) }
	if i := slices.IndexFunc(guideTypes, prefix); i >= 0 {
		kind = guideTypes[i]
	} else if i := slices.IndexFunc(otherTypes, prefix); i >= 0 {
		warn("%s is outside diagrams.md's types; check that it reads well on the board", otherTypes[i])
		return
	} else {
		bad("first line %q is not a mermaid diagram type (diagrams.md: flowchart, sequenceDiagram, stateDiagram-v2, erDiagram, classDiagram, mindmap)", head)
		return
	}
	if kind == "graph" {
		warn("use flowchart instead of graph")
	}
	if (kind == "flowchart" || kind == "graph") && !flowDirRe.MatchString(head) {
		warn("give the flowchart a direction: flowchart LR (or TD)")
	}
	nodes := map[string]bool{}
	braces := 0
	for i, l := range lines[1:] {
		n := i + 2
		if strings.Count(l, `"`)%2 == 1 {
			if kind == "flowchart" || kind == "graph" || kind == "classDiagram" { // a stray quote breaks these parsers only
				bad("line %d: unbalanced quote: %s", n, l)
				continue
			}
			warn("line %d: unbalanced quote: %s", n, l)
		}
		switch kind {
		case "flowchart", "graph":
			if strings.HasPrefix(l, "classDef ") || strings.HasPrefix(l, "class ") || strings.HasPrefix(l, "style ") {
				continue
			}
			plain := edgeTextRe.ReplaceAllString(quotedRe.ReplaceAllString(l, `""`), "||")
			if !strings.HasPrefix(l, "subgraph ") { // a subgraph is a group, not a node: it doesn't count toward the size limit
				for _, m := range flowNodeRe.FindAllStringSubmatch(plain, -1) {
					nodes[m[1]] = true
				}
			}
			for _, m := range flowLabelRe.FindAllStringSubmatch(plain, -1) {
				if strings.ContainsAny(m[1], "(){}[]") {
					bad(`line %d: quote labels with punctuation: A["..."]`, n)
					break
				}
			}
		case "erDiagram":
			if strings.Contains(l, "--") || strings.Contains(l, "..") { // a relation: its o{ and }o are cardinality, not blocks
				if !erRelRe.MatchString(l) {
					bad("line %d: relation should read A ||--o{ B : label", n)
				}
			} else {
				braces += strings.Count(l, "{") - strings.Count(l, "}")
			}
		case "classDiagram":
			braces += strings.Count(l, "{") - strings.Count(l, "}")
		}
	}
	if braces != 0 {
		bad("unbalanced { }")
	}
	if len(nodes) > 15 {
		warn("%d nodes: split it, over about 15 is hard to read", len(nodes))
	}
	return
}

// DiagramProblems lists, per mermaid block of a plan, what breaks rendering (errs) and the style advice (warns); "" when none.
func DiagramProblems(md string) (errs, warns string) {
	var e, w strings.Builder
	for i, m := range mermaidFenceRe.FindAllStringSubmatch(md, -1) {
		be, bw := CheckDiagram(m[1])
		if len(be) > 0 {
			fmt.Fprintf(&e, "\ndiagram %d:\n  - %s", i+1, strings.Join(be, "\n  - "))
		}
		if len(bw) > 0 {
			fmt.Fprintf(&w, "\ndiagram %d:\n  - %s", i+1, strings.Join(bw, "\n  - "))
		}
	}
	return e.String(), w.String()
}
