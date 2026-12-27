package cli

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

type treeRenderNode struct {
	id, label string
}

type treeRenderEdge struct {
	from, to string
	label    string
	dashed   bool
}

func buildTreeRenderGraph(g TreeGraph) ([]treeRenderNode, []treeRenderEdge) {
	roles := append([]TreeRole(nil), g.Roles...)
	asks := append([]TreeAsk(nil), g.Asks...)
	deps := append([]TreeDepEdge(nil), g.DepEdges...)
	sort.Slice(roles, func(i, j int) bool { return roles[i].Role < roles[j].Role })
	sort.Slice(asks, func(i, j int) bool { return asks[i].ID < asks[j].ID })
	sort.Slice(deps, func(i, j int) bool {
		if deps[i].Consumer != deps[j].Consumer {
			return deps[i].Consumer < deps[j].Consumer
		}
		if deps[i].Provider != deps[j].Provider {
			return deps[i].Provider < deps[j].Provider
		}
		if deps[i].Status != deps[j].Status {
			return deps[i].Status < deps[j].Status
		}
		return deps[i].ID < deps[j].ID
	})

	nodes := make([]treeRenderNode, 0, len(roles)+len(asks))
	roleIDs, askIDs := make(map[string]string, len(roles)), make(map[string]string, len(asks))
	for i, role := range roles {
		id := fmt.Sprintf("r%d", i)
		roleIDs[role.Role] = id
		label := fmt.Sprintf("%s\ntier=%s\nstate=%s", role.Role, role.Tier, role.State)
		if role.LiveState != "" {
			label += "\nlive=" + role.LiveState
		}
		if role.Workflow != nil {
			label += fmt.Sprintf("\nworkflow=%s\nrework=%d/%d", role.Workflow.Stage, role.Workflow.ReworkCount, role.Workflow.MaxRework)
		}
		label += fmt.Sprintf("\nblocks=%d", role.Blocks)
		nodes = append(nodes, treeRenderNode{id: id, label: label})
	}
	for i, ask := range asks {
		id := fmt.Sprintf("a%d", i)
		askIDs["ask:"+ask.ID] = id
		label := fmt.Sprintf("%s\nstate=%s\nblocks=%d", ask.ID, ask.State, ask.Blocks)
		nodes = append(nodes, treeRenderNode{id: id, label: label})
	}

	depRefs := map[string]bool{}
	for _, edge := range deps {
		for _, ref := range []string{edge.Provider, edge.Consumer} {
			if _, isAsk := askIDs[ref]; !isAsk {
				depRefs[ref] = true
			}
		}
	}
	refs := make([]string, 0, len(depRefs))
	for ref := range depRefs {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	refIDs := make(map[string]string, len(refs))
	for i, ref := range refs {
		id := fmt.Sprintf("d%d", i)
		refIDs[ref] = id
		nodes = append(nodes, treeRenderNode{id: id, label: ref})
	}
	refNodeID := func(ref string) string {
		if id, ok := askIDs[ref]; ok {
			return id
		}
		return refIDs[ref]
	}

	edges := make([]treeRenderEdge, 0, len(roles)+len(asks)+len(deps))
	for _, role := range roles {
		if role.ParentRole == "" {
			continue
		}
		if parentID, ok := roleIDs[role.ParentRole]; ok {
			edges = append(edges, treeRenderEdge{from: parentID, to: roleIDs[role.Role]})
		}
	}
	for _, ask := range asks {
		if toID, ok := roleIDs[ask.To]; ok {
			edges = append(edges, treeRenderEdge{from: askIDs["ask:"+ask.ID], to: toID})
		}
	}
	for _, dep := range deps {
		edges = append(edges, treeRenderEdge{from: refNodeID(dep.Provider), to: refNodeID(dep.Consumer), label: fmt.Sprintf("%s, blocks=%d", dep.Status, dep.Blocks), dashed: true})
	}
	return nodes, edges
}

func escapeMermaidLabel(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\r", "\n")
	var b strings.Builder
	for _, r := range value {
		switch r {
		case '\n':
			b.WriteString("<br/>")
		case '"':
			b.WriteString("#34;")
		case '\\':
			b.WriteString("#92;")
		case '[':
			b.WriteString("#91;")
		case ']':
			b.WriteString("#93;")
		case '(':
			b.WriteString("#40;")
		case ')':
			b.WriteString("#41;")
		case ':':
			b.WriteString("#58;")
		case '#':
			b.WriteString("#35;")
		case '&':
			b.WriteString("#38;")
		case '<':
			b.WriteString("#60;")
		case '>':
			b.WriteString("#62;")
		case ';':
			b.WriteString("#59;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func escapeDOTLabel(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\r", "\n")
	return strings.NewReplacer("\\", "\\\\", `"`, `\"`, "\n", `\n`).Replace(value)
}

func renderTreeMermaid(w io.Writer, g TreeGraph) error {
	nodes, edges := buildTreeRenderGraph(g)
	var b strings.Builder
	b.WriteString("flowchart TD\n")
	for _, node := range nodes {
		fmt.Fprintf(&b, "%s[\"%s\"]\n", node.id, escapeMermaidLabel(node.label))
	}
	for _, edge := range edges {
		if edge.dashed {
			fmt.Fprintf(&b, "%s -. \"%s\" .-> %s\n", edge.from, escapeMermaidLabel(edge.label), edge.to)
		} else {
			fmt.Fprintf(&b, "%s --> %s\n", edge.from, edge.to)
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func renderTreeDOT(w io.Writer, g TreeGraph) error {
	nodes, edges := buildTreeRenderGraph(g)
	var b strings.Builder
	b.WriteString("digraph herdarchy {\n")
	for _, node := range nodes {
		fmt.Fprintf(&b, "  %s [label=\"%s\"];\n", node.id, escapeDOTLabel(node.label))
	}
	for _, edge := range edges {
		if edge.dashed {
			fmt.Fprintf(&b, "  %s -> %s [style=dashed, label=\"%s\"];\n", edge.from, edge.to, escapeDOTLabel(edge.label))
		} else {
			fmt.Fprintf(&b, "  %s -> %s;\n", edge.from, edge.to)
		}
	}
	b.WriteString("}\n")
	_, err := io.WriteString(w, b.String())
	return err
}
