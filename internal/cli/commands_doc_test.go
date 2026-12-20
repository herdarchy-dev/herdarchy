package cli

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestCommandTreeMatchesDocs(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "commands.md"))
	if err != nil {
		t.Fatalf("read docs/commands.md: %v", err)
	}
	documented, documentedChildren, err := parseDocumentedCommandTree(string(doc))
	if err != nil {
		t.Fatal(err)
	}

	actual := map[string]bool{}
	actualChildren := map[string][]string{}
	actualParents := []string{}
	root := newRoot(Env{})
	actual[root.CommandPath()] = root.Hidden || root.Annotations[internalCommandAnnotation] == "true"
	var walk func(*cobra.Command)
	walk = func(parent *cobra.Command) {
		parentPath := parent.CommandPath()
		actualParents = append(actualParents, parentPath)
		for _, child := range parent.Commands() {
			path := child.CommandPath()
			actual[path] = child.Hidden || child.Annotations[internalCommandAnnotation] == "true"
			actualChildren[parentPath] = append(actualChildren[parentPath], child.Name())
			walk(child)
		}
	}
	walk(root)

	// Cobra may add help and completion commands automatically. Keep either in
	// the comparison only when docs/commands.md lists that full command path.
	for path := range actual {
		name := path[strings.LastIndex(path, " ")+1:]
		if name == "help" || name == "completion" {
			if _, documentedPath := documented[path]; documentedPath {
				continue
			}
			delete(actual, path)
			parentPath := strings.TrimSuffix(path, " "+name)
			children := actualChildren[parentPath]
			for i, child := range children {
				if child == name {
					actualChildren[parentPath] = append(children[:i], children[i+1:]...)
					break
				}
			}
		}
	}
	if mismatch := firstCommandOrderMismatch(actualParents, actualChildren, documentedChildren); mismatch != "" {
		t.Fatalf("docs/commands.md command order differs from Cobra: %s", mismatch)
	}

	var missing, extra, internalMismatch []string
	for path, isInternal := range actual {
		docInternal, documentedPath := documented[path]
		if !documentedPath {
			missing = append(missing, path)
		}
		if documentedPath && docInternal != isInternal {
			internalMismatch = append(internalMismatch, fmt.Sprintf("%s (code internal=%t, docs internal=%t)", path, isInternal, docInternal))
		}
	}
	for path := range documented {
		if _, exists := actual[path]; !exists {
			extra = append(extra, path)
		}
	}
	if len(missing)+len(extra)+len(internalMismatch) > 0 {
		sort.Strings(missing)
		sort.Strings(extra)
		sort.Strings(internalMismatch)
		t.Fatalf("docs/commands.md command tree differs from the CLI:\n  missing from docs: %s\n  extra in docs: %s\n  internal marker mismatches: %s",
			formatCommandPaths(missing), formatCommandPaths(extra), formatCommandPaths(internalMismatch))
	}
}

func parseDocumentedCommandTree(doc string) (map[string]bool, map[string][]string, error) {
	heading := strings.Index(doc, "## Command tree")
	if heading < 0 {
		return nil, nil, fmt.Errorf("docs/commands.md has no ## Command tree section")
	}
	fence := strings.Index(doc[heading:], "```text")
	if fence < 0 {
		return nil, nil, fmt.Errorf("## Command tree has no ```text block")
	}
	fence += heading
	lineEnd := strings.Index(doc[fence:], "\n")
	if lineEnd < 0 {
		return nil, nil, fmt.Errorf("## Command tree text block has no body")
	}
	start := fence + lineEnd + 1
	end := strings.Index(doc[start:], "```")
	if end < 0 {
		return nil, nil, fmt.Errorf("## Command tree text block is not closed")
	}

	commands := map[string]bool{}
	children := map[string][]string{}
	lines := bufio.NewScanner(strings.NewReader(doc[start : start+end]))
	var stack []string
	for lines.Scan() {
		line := lines.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed == "herdarchy" {
			stack = []string{"herdarchy"}
			commands["herdarchy"] = false
			children["herdarchy"] = nil
			continue
		}

		branch := strings.Index(line, "├── ")
		branchWidth := len("├── ")
		if branch < 0 {
			branch = strings.Index(line, "└── ")
			branchWidth = len("└── ")
		}
		if branch < 0 {
			continue
		}
		if len(stack) == 0 {
			return nil, nil, fmt.Errorf("command tree command appears before herdarchy root: %q", line)
		}
		indent := strings.ReplaceAll(line[:branch], "│   ", "    ")
		if len(indent)%4 != 0 {
			return nil, nil, fmt.Errorf("command tree has malformed indentation: %q", line)
		}
		level := len(indent)/4 + 1
		if level > len(stack) {
			return nil, nil, fmt.Errorf("command tree skips a parent at level %d: %q", level, line)
		}
		fields := strings.Fields(line[branch+branchWidth:])
		if len(fields) == 0 {
			return nil, nil, fmt.Errorf("command tree has an empty command name: %q", line)
		}
		stack = stack[:level]
		parentPath := strings.Join(stack, " ")
		stack = append(stack, fields[0])
		path := strings.Join(stack, " ")
		internal := false
		for _, field := range fields[1:] {
			if field == "[internal]" {
				internal = true
			}
		}
		commands[path] = internal
		children[parentPath] = append(children[parentPath], fields[0])
	}
	if err := lines.Err(); err != nil {
		return nil, nil, fmt.Errorf("read command tree: %w", err)
	}
	if _, ok := commands["herdarchy"]; !ok {
		return nil, nil, fmt.Errorf("## Command tree text block has no herdarchy root")
	}
	return commands, children, nil
}

func firstCommandOrderMismatch(parents []string, actual, documented map[string][]string) string {
	for _, parent := range parents {
		want := actual[parent]
		got := documented[parent]
		for i := 0; i < len(want) || i < len(got); i++ {
			wantName := "<end>"
			if i < len(want) {
				wantName = want[i]
			}
			gotName := "<end>"
			if i < len(got) {
				gotName = got[i]
			}
			if wantName != gotName {
				return fmt.Sprintf("%s child %d: Cobra has %q, docs have %q", parent, i+1, wantName, gotName)
			}
		}
	}
	return ""
}

func formatCommandPaths(paths []string) string {
	if len(paths) == 0 {
		return "none"
	}
	return strings.Join(paths, ", ")
}
