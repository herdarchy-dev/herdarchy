package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func policyOverrideHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	return h
}
func policyData(d map[string]any) map[string]any { return d["data"].(map[string]any) }
func policyCheck(t *testing.T, ok bool, f string, a ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(f, a...)
	}
}

func TestPolicyOverrideSetStatusClearJSON(t *testing.T) {
	h := policyOverrideHarness(t)
	c, d := h.result("policy", "override", "set", "--worker-kind", "claude", "--review-backend", "codex", "--max-concurrent", "codex=2", "--until", "+10m", "--reason", "fixture")
	policyCheck(t, c == ExitOK && len(policyData(d)["overrides"].([]any)) == 3, "set: %d %v", c, d)
	c, d = h.result("policy", "override", "status", "--include-expired")
	x := policyData(d)
	policyCheck(t, c == ExitOK && len(x["overrides"].([]any)) == 3 && len(x["events"].([]any)) == 3, "status: %d %v", c, x)
	c, d = h.result("policy", "override", "clear", "--key", "worker_kind", "--reason", "done")
	policyCheck(t, c == ExitOK && policyData(d)["cleared"] == float64(1), "clear key: %d %v", c, d)
	c, d = h.result("policy", "override", "clear", "--all", "--reason", "done")
	policyCheck(t, c == ExitOK && policyData(d)["cleared"] == float64(2), "clear all: %d %v", c, d)
}

func TestPolicyOverrideStatusHumanOutput(t *testing.T) {
	h := policyOverrideHarness(t)
	h.result("policy", "override", "set", "--worker-kind", "claude", "--until", "+10m", "--reason", "fixture")
	if code := h.run("policy", "override", "status", "--include-expired"); code != ExitOK {
		t.Fatalf("status exit %d: %s", code, h.stderr.String())
	}
	out := h.stdout.String()
	if !strings.Contains(out, "worker_kind=claude") || !strings.Contains(out, "reason=\"fixture\"") ||
		!strings.Contains(out, "expires_at=2030-01-01T09:10:00Z") || !strings.Contains(out, "actor=operator") ||
		!strings.Contains(out, "Recent events:") || strings.Contains(out, "0x") {
		t.Fatalf("status output is not labeled and readable: %q", out)
	}
	if code := h.run("policy", "override", "status"); code != ExitOK || strings.Contains(h.stdout.String(), "Recent events:") {
		t.Fatalf("status without --include-expired: exit %d, output %q", code, h.stdout.String())
	}
}

func TestPolicyOverrideActorFallsBackOutsideNamedPane(t *testing.T) {
	h := policyOverrideHarness(t)
	h.env = map[string]string{"HERDR_PANE_ID": "w1:p99"}
	c, d := h.result("policy", "override", "set", "--worker-kind", "claude", "--until", "+1m", "--reason", "fixture")
	if c != ExitOK || policyData(d)["overrides"].([]any)[0].(map[string]any)["set_by"] != "operator" {
		t.Fatalf("anonymous pane actor: exit %d, %v", c, d)
	}
}

func TestPolicyOverrideInvalidInputs(t *testing.T) {
	h := policyOverrideHarness(t)
	for _, tc := range []struct {
		name, code string
		exit       int
		args       []string
	}{
		{"zero ttl", store.CodePolicyRefused, ExitRefused, []string{"--worker-kind", "agy", "--until", "+0s", "--reason", "x"}},
		{"negative ttl", store.CodePolicyRefused, ExitRefused, []string{"--worker-kind", "agy", "--until", "+-1s", "--reason", "x"}},
		{"long ttl", store.CodePolicyRefused, ExitRefused, []string{"--worker-kind", "agy", "--until", "+25h", "--reason", "x"}},
		{"bad value", store.CodePolicyRefused, ExitRefused, []string{"--worker-kind", "other", "--until", "+1m", "--reason", "x"}},
		{"bad key", store.CodePolicyRefused, ExitRefused, []string{"--max-concurrent", "other=1", "--until", "+1m", "--reason", "x"}},
		{"bad limit", store.CodePolicyRefused, ExitRefused, []string{"--max-concurrent", "codex=-1", "--until", "+1m", "--reason", "x"}},
		{"duplicate limit kind", "invalid_invocation", ExitError, []string{"--max-concurrent", "codex=1", "--max-concurrent", "codex=2", "--until", "+1m", "--reason", "x"}},
		{"missing override", "invalid_invocation", ExitError, []string{"--until", "+1m", "--reason", "x"}},
		{"empty reason", "invalid_invocation", ExitError, []string{"--worker-kind", "agy", "--until", "+1m", "--reason", " "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, d := h.result(append([]string{"policy", "override", "set"}, tc.args...)...)
			assertError(t, c, d, tc.exit, tc.code)
		})
	}
	for _, a := range [][]string{{"--reason", "x"}, {"--key", "worker_kind", "--all", "--reason", "x"}, {"--all=false", "--reason", "x"}} {
		c, d := h.result(append([]string{"policy", "override", "clear"}, a...)...)
		assertError(t, c, d, ExitError, "invalid_invocation")
	}
	c, d := h.result("policy", "override", "clear", "--key", "unknown", "--reason", "x")
	assertError(t, c, d, ExitRefused, store.CodePolicyRefused)
	c, d = h.result("policy", "override", "set", "--worker-kind", "agy", "--until", "+bad", "--reason", "x")
	if c != ExitError || !strings.HasPrefix(d["error"].(map[string]any)["message"].(string), `--until "+bad":`) {
		t.Fatalf("bad duration diagnostic: exit %d, %v", c, d)
	}
}

func TestPolicyOverrideExpiredStatus(t *testing.T) {
	h := policyOverrideHarness(t)
	h.result("policy", "override", "set", "--max-concurrent", "codex=1", "--until", "+1s", "--reason", "fixture")
	h.at = h.now().Add(time.Second)
	c, d := h.result("policy", "override", "status", "--include-expired")
	x := policyData(d)
	policyCheck(t, c == ExitOK && len(x["overrides"].([]any)) == 0 && len(x["events"].([]any)) == 1, "expired status: %d %v", c, x)
}
