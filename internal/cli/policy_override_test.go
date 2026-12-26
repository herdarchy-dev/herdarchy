package cli

import (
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
}

func TestPolicyOverrideExpiredStatus(t *testing.T) {
	h := policyOverrideHarness(t)
	h.result("policy", "override", "set", "--max-concurrent", "codex=1", "--until", "+1s", "--reason", "fixture")
	h.at = h.now().Add(time.Second)
	c, d := h.result("policy", "override", "status", "--include-expired")
	x := policyData(d)
	policyCheck(t, c == ExitOK && len(x["overrides"].([]any)) == 0 && len(x["events"].([]any)) == 1, "expired status: %d %v", c, x)
}
