package cli

import (
	"errors"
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
	herdrDown = true
	if got := show("--json"); strings.Contains(got, "live_state") {
		t.Fatalf("herdr failure did not degrade to store-only output: %s", got)
	}
	if code := h.run("tree", "show", "--format", "dot"); code != ExitError || !strings.Contains(h.stderr.String(), "only text is supported") {
		t.Fatalf("unsupported format exit=%d stderr=%q", code, h.stderr.String())
	}
}
