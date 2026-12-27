package cli

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func TestTreeShowDeterministicCombinedGraphAndHerdrFallback(t *testing.T) {
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	storetest.Exec(t, h.storeRoot(), `INSERT INTO roles(role,parent_role,tier,machine,pane_id,worktree_path,state,created_at,updated_at,workflow,max_rework) VALUES
		('meta',NULL,'meta','local','meta-pane','','active','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z','',0),('lead-alpha','meta','lead','local','lead-pane','','active','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z','',0),
		('worker-source','lead-alpha','worker','local','source-pane','/example/repo','active','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z','impl-review',3),('worker-blocked','lead-alpha','worker','local','blocked-pane','','active','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z','',0),
		('worker-downstream','lead-alpha','worker','local','downstream-pane','','active','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z','',0),
		('worker-old','meta','worker','local','','','closed','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z','',0)`,
		`INSERT INTO messages(message_id,sender,recipient,kind,body,wakes,due,due_after_sec,state,sent_at) VALUES
		('source-ask','meta','worker-source','ask','source',1,'2030-01-01T00:00:00Z',NULL,'sent','2020-01-01T00:00:00Z'),('waiting-ask','lead-alpha','worker-blocked','ask','waiting',1,NULL,1800,'waiting','2020-01-01T00:00:00Z'),
		('downstream-ask','lead-alpha','worker-downstream','ask','waiting',1,NULL,1800,'waiting','2020-01-01T00:00:00Z'),('stale-provider','meta','worker-source','ask','answered',1,'2030-01-01T00:00:00Z',NULL,'answered','2020-01-01T00:00:00Z')`,
		`INSERT INTO dep_edges(edge_id,consumer_kind,consumer_ref,provider_kind,provider_ref,condition,state,bound_fingerprint,created_by,created_at,updated_at) VALUES
		('edge-wait','ask','ask:waiting-ask','ask','ask:source-ask','complete','pending',NULL,'lead-alpha','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z'),('edge-downstream','ask','ask:downstream-ask','ask','ask:waiting-ask','complete','pending',NULL,'lead-alpha','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z'),
		('edge-stale','ask','ask:source-ask','ask','ask:stale-provider','complete','satisfied','old','lead-alpha','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z')`)
	storetest.Exec(t, h.storeRoot(), `INSERT INTO reviews(review_id,git_common_dir,branch,head_sha,backend,verdict,created_at) VALUES('review-example','/example/repo/.git','topic','head-example','codex','REJECT','2030-01-01T09:00:00Z')`)
	herdrDown := false
	gitOutput := map[string]string{"rev-parse HEAD": "head-example", "rev-parse --path-format=absolute --git-common-dir": "/example/repo/.git", "rev-parse --abbrev-ref HEAD": "topic"}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" {
			if herdrDown {
				return nil, errors.New("herdr unavailable")
			}
			return []byte(`{"result":{"agents":[{"name":"worker-source","pane_id":"source-pane","agent_status":"working"}]}}`), nil
		}
		if name == "git" && gitOutput[strings.Join(args[2:], " ")] != "" {
			return []byte(gitOutput[strings.Join(args[2:], " ")] + "\n"), nil
		}
		return nil, errors.New("fixture command unavailable")
	}
	show := func(args ...string) string {
		if code := h.run(append([]string{"tree", "show"}, args...)...); code != ExitOK {
			t.Fatalf("tree show exit=%d: %s", code, h.stderr.String())
		}
		return h.stdout.String()
	}
	first := show("--json")
	if first != show("--json") {
		t.Fatal("JSON output is not deterministic")
	}
	for _, want := range []string{`"status":"waiting"`, `"status":"stale"`, `"rework_count":1`, `"max_rework":3`, `"blocks":2`, `"live_state":"working"`} {
		if !strings.Contains(first, want) {
			t.Errorf("JSON missing %s: %s", want, first)
		}
	}
	if strings.Contains(first, `"role":"worker-old"`) {
		t.Fatal("default output included a closed role")
	}
	if !strings.Contains(show("--all", "--json"), `"role":"worker-old"`) {
		t.Fatal("--all omitted a closed role")
	}
	textOut := show()
	if textOut != show() || !strings.Contains(textOut, "workflow=implement rework=1/3") || !strings.Contains(textOut, "blocks=2") {
		t.Fatalf("text output is non-deterministic or missing workflow/bottleneck: %s", textOut)
	}
	mermaidOut := show("--format", "mermaid")
	dotOut := show("--format", "dot")
	if mermaidOut != show("--format", "mermaid") || dotOut != show("--format", "dot") {
		t.Fatal("diagram output is not deterministic")
	}
	if !strings.Contains(mermaidOut, "worker-source<br/>tier=worker<br/>state=active<br/>live=working<br/>workflow=implement<br/>rework=1/3<br/>blocks=") ||
		!strings.Contains(mermaidOut, "waiting-ask<br/>state=waiting<br/>blocks=") {
		t.Fatalf("diagram labels omit role or ask state: %s", mermaidOut)
	}
	for _, edge := range []struct{ mermaid, dot string }{
		{"r1 --> r0", "r1 -> r0;"}, // parent role to child role
		{"a0 --> r3", "a0 -> r3;"}, // ask to its recipient
		{`a1 -. "waiting, blocks=`, `a1 -> a2 [style=dashed, label="waiting, blocks=`}, // prerequisite to waiting ask
	} {
		if !strings.Contains(mermaidOut, edge.mermaid) || !strings.Contains(dotOut, edge.dot) {
			t.Errorf("missing graph direction (%s, %s)", edge.mermaid, edge.dot)
		}
	}
	var result struct {
		Data TreeGraph `json:"data"`
	}
	if err := json.Unmarshal([]byte(first), &result); err != nil {
		t.Fatalf("decode JSON graph: %v", err)
	}
	graph := result.Data
	countDeclarations := func(output string, prefix byte, marker string) int {
		count := 0
		for _, line := range strings.Split(output, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, string(prefix)) && strings.Contains(line, marker) {
				count++
			}
		}
		return count
	}
	wantBlocks := map[int]int{}
	for _, role := range graph.Roles {
		wantBlocks[role.Blocks]++
	}
	for _, ask := range graph.Asks {
		wantBlocks[ask.Blocks]++
	}
	for _, edge := range graph.DepEdges {
		wantBlocks[edge.Blocks]++
	}
	for format, output := range map[string]string{"text": textOut, "mermaid": mermaidOut, "dot": dotOut} {
		for value, want := range wantBlocks {
			if got := strings.Count(output, "blocks="+strconv.Itoa(value)); got != want {
				t.Errorf("%s blocks=%d count=%d, want %d", format, value, got, want)
			}
		}
	}
	sections := strings.SplitN(textOut, "Waiting/open asks:\n", 2)
	roleLines := strings.TrimSpace(strings.TrimPrefix(sections[0], "Roles:\n"))
	askAndEdges := strings.SplitN(sections[1], "Dependency edges:\n", 2)
	if got := len(strings.Split(roleLines, "\n")); got != len(graph.Roles) {
		t.Errorf("text roles=%d, JSON roles=%d", got, len(graph.Roles))
	}
	if got := len(strings.Split(strings.TrimSpace(askAndEdges[0]), "\n")); got != len(graph.Asks) {
		t.Errorf("text asks=%d, JSON asks=%d", got, len(graph.Asks))
	}
	if got := len(strings.Split(strings.TrimSpace(askAndEdges[1]), "\n")); got != len(graph.DepEdges) {
		t.Errorf("text dependency edges=%d, JSON edges=%d", got, len(graph.DepEdges))
	}
	for name, out := range map[string]string{"mermaid": mermaidOut, "dot": dotOut} {
		marker := "[\""
		if name == "dot" {
			marker = " [label=\""
		}
		for _, kind := range []struct {
			prefix byte
			count  int
		}{{'r', len(graph.Roles)}, {'a', len(graph.Asks)}} {
			if got := countDeclarations(out, kind.prefix, marker); got != kind.count {
				t.Errorf("%s %c nodes=%d, JSON count=%d", name, kind.prefix, got, kind.count)
			}
		}
	}
	statusCounts := map[string]int{}
	for _, edge := range graph.DepEdges {
		statusCounts[edge.Status]++
	}
	for status, want := range statusCounts {
		if got := strings.Count(textOut, "status="+status); got != want {
			t.Errorf("text status %s count=%d, JSON count=%d", status, got, want)
		}
		if got := strings.Count(mermaidOut, `. "`+status+`, blocks=`); got != want {
			t.Errorf("Mermaid status %s count=%d, JSON count=%d", status, got, want)
		}
		if got := strings.Count(dotOut, `label="`+status+`, blocks=`); got != want {
			t.Errorf("DOT status %s count=%d, JSON count=%d", status, got, want)
		}
	}
	herdrDown = true
	if got := show("--json"); strings.Contains(got, "live_state") {
		t.Fatalf("herdr failure did not degrade to store-only output: %s", got)
	}
	if code := h.run("tree", "show", "--format", "unknown"); code != ExitError || !strings.Contains(h.stderr.String(), "valid formats: text, mermaid, dot") {
		t.Fatalf("unsupported format exit=%d stderr=%q", code, h.stderr.String())
	}
	for _, format := range []string{"mermaid", "dot"} {
		if code := h.run("tree", "show", "--json", "--format", format); code != ExitError || !strings.Contains(h.stderr.String(), "--json cannot be combined") {
			t.Fatalf("JSON plus %s exit=%d stderr=%q", format, code, h.stderr.String())
		}
	}
}

func TestTreeRenderEscapesStoredValues(t *testing.T) {
	special := "name \"quoted\" \\ [x] (y):#&<>;\nnext"
	g := TreeGraph{
		Roles: []TreeRole{{Role: special, Tier: "worker", State: "active"}},
		Asks:  []TreeAsk{{ID: special, To: special, State: "waiting", Blocks: 1}},
		DepEdges: []TreeDepEdge{
			{Consumer: "task:" + special, Provider: "pr:owner/repo#12", Status: "waiting"},
			{Consumer: "decision:" + special, Provider: "pr:owner/repo#12", Status: "failed"},
		},
	}
	var mermaid, dot strings.Builder
	if err := renderTreeMermaid(&mermaid, g); err != nil {
		t.Fatal(err)
	}
	if err := renderTreeDOT(&dot, g); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"flowchart TD", "#34;", "#92;", "#91;", "#93;", "#40;", "#41;", "#58;", "#35;", "#38;", "#60;", "#62;", "#59;", "<br/>", `-. "waiting, blocks=`, `-. "failed, blocks=`} {
		if !strings.Contains(mermaid.String(), want) {
			t.Errorf("Mermaid output missing %q: %s", want, mermaid.String())
		}
	}
	if strings.Count(mermaid.String(), "pr#58;owner/repo#35;12") != 1 {
		t.Errorf("Mermaid did not share the dependency reference node: %s", mermaid.String())
	}
	if !strings.Contains(dot.String(), "digraph herdarchy {") || !strings.Contains(dot.String(), `name \"quoted\" \\ [x] (y):#&<>;\nnext`) {
		t.Errorf("DOT output did not preserve escaped label contents: %s", dot.String())
	}
	if strings.Count(dot.String(), `[label="pr:owner/repo#12"];`) != 1 {
		t.Errorf("DOT did not share the dependency reference node: %s", dot.String())
	}
	var emptyMermaid, emptyDOT strings.Builder
	if err := renderTreeMermaid(&emptyMermaid, TreeGraph{}); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(emptyMermaid.String()); got != "flowchart TD" {
		t.Errorf("empty Mermaid graph is invalid: %q", got)
	}
	if err := renderTreeDOT(&emptyDOT, TreeGraph{}); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(emptyDOT.String()); got != "digraph herdarchy {\n}" {
		t.Errorf("empty DOT graph is invalid: %q", got)
	}
}
