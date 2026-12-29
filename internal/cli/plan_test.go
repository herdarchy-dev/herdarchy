package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func planRequire(t *testing.T, ok bool, msg string) {
	t.Helper()
	if !ok {
		t.Fatal(msg)
	}
}

func TestPlanTOMLAndValidation(t *testing.T) {
	p := filepath.Join(t.TempDir(), "plan.toml")
	planRequire(t, os.WriteFile(p, []byte("plan_id='p'\nextra=1\n[[steps]]\nid='a'\nto='w1'\nbody='x'"), 0600) == nil, "write TOML")
	_, err := readPlan(p)
	planRequire(t, err != nil, "unknown TOML key")
	for _, tc := range []struct {
		name  string
		steps []planStep
	}{
		{"cycle", []planStep{{ID: "a", To: "w1", After: []string{"b"}, Body: "a"}, {ID: "b", To: "lead", After: []string{"a"}, Body: "b"}}},
		{"self", []planStep{{ID: "a", To: "w1", After: []string{"a"}, Body: "a"}}},
		{"missing ref", []planStep{{ID: "a", To: "w1", After: []string{"missing"}, Body: "a"}}},
		{"duplicate", []planStep{{ID: "a", To: "w1", Body: "a"}, {ID: "a", To: "lead", Body: "b"}}},
		{"note with after", []planStep{{ID: "a", To: "w1", Kind: "note", After: []string{"decision:x"}, Body: "a"}}},
		{"note prerequisite", []planStep{{ID: "a", To: "w1", After: []string{"b"}, Body: "a"}, {ID: "b", To: "lead", Kind: "note", Body: "b"}}},
	} {
		_, err := normalizePlan(planManifest{PlanID: "p", Steps: tc.steps}, "meta", clock)
		planRequire(t, err != nil, tc.name+" should fail")
	}
}

func TestPlanApplyDryRunAtomicIdempotentConflict(t *testing.T) {
	h := newDepWakeHarness(t)
	file := filepath.Join(t.TempDir(), "plan.toml")
	write := func(body, due, gatedDue string) error {
		return os.WriteFile(file, []byte("plan_id='phase1'\n[[steps]]\nid='gated'\nto='w1'\nafter=['decision:gate']\ndue='"+gatedDue+"'\nbody='"+body+"'\n[[steps]]\nid='direct'\nto='consumer'\ndue='"+due+"'\nbody='FYI'\n"), 0600)
	}
	for _, args := range [][]string{{"--dry-run"}, {"--dry-run", "--json"}} {
		planRequire(t, write("work", "+30m", "2030-01-01T09:30:00Z") == nil, "write manifest")
		planRequire(t, h.run(append([]string{"plan", "apply", "--file", file}, args...)...) == ExitOK, "dry-run")
	}
	check := func(q, want string) { planRequire(t, strings.Join(h.rows(q), ",") == want, q) }
	check("SELECT count(*) FROM messages", "0")
	code, doc := h.result("plan", "apply", "--file", file)
	planRequire(t, code == ExitOK && doc["outcome"] == "ok", "apply")
	check("SELECT kind||'|'||state||'|'||recipient FROM messages ORDER BY seq", "ask|waiting|w1,ask|sent|consumer")
	check("SELECT count(*) FROM dep_edges", "1")
	planRequire(t, strings.Join(promptedPanes(h), ",") == "p-consumer", "sent ask wake")
	id := h.rows("SELECT message_id FROM messages WHERE recipient='consumer'")[0]
	h.env = map[string]string{"HERDR_PANE_ID": "p-consumer"}
	planRequire(t, h.run("mail", "reply", id, "complete") == ExitOK, "reply to plan step")
	h.env = map[string]string{"HERDR_PANE_ID": metaPane}
	h.at = clock.Add(1e9)
	code, doc = h.result("plan", "apply", "--file", file)
	planRequire(t, code == ExitOK && doc["data"].(map[string]any)["idempotent"] == true, "idempotent reapply")
	planRequire(t, strings.Join(promptedPanes(h), ",") == "p-consumer", "idempotent reapply woke")
	h.env = map[string]string{"HERDR_PANE_ID": leadPane}
	code, doc = h.result("plan", "apply", "--file", file)
	planRequire(t, code == ExitRefused && doc["error"].(map[string]any)["code"] == "plan_conflict", "different caller conflict: "+h.stderr.String())
	planRequire(t, write("work", "+45m", "2030-01-01T09:30:00Z") == nil, "change due")
	code, doc = h.result("plan", "apply", "--file", file)
	planRequire(t, code == ExitRefused && doc["error"].(map[string]any)["code"] == "plan_conflict", "due conflict refused")
	check("SELECT count(*) FROM messages", "3")
	planRequire(t, os.WriteFile(file, []byte("plan_id='p'\n[[steps]]\nid='a'\nto='missing'\nbody='x'\n"), 0600) == nil, "write missing role plan")
	code, doc = h.result("plan", "apply", "--file", file, "--dry-run")
	planRequire(t, code == ExitRefused && doc["error"].(map[string]any)["code"] == "plan_invalid", "missing role refused")
}
