package cli

import (
	"cmp"
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command"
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
	c, d := h.result("policy", "override", "set", "--worker-kind", "claude", "--review-backend", "codex", "--max-concurrent", "codex=2", "--max-concurrent", "profile:profile-a=1", "--until", "+10m", "--reason", "fixture")
	policyCheck(t, c == ExitOK && len(policyData(d)["overrides"].([]any)) == 4, "set: %d %v", c, d)
	c, d = h.result("policy", "override", "status", "--include-expired")
	x := policyData(d)
	policyCheck(t, c == ExitOK && len(x["overrides"].([]any)) == 4 && len(x["events"].([]any)) == 4, "status: %d %v", c, x)
	c, d = h.result("policy", "override", "clear", "--key", "worker_kind", "--reason", "done")
	policyCheck(t, c == ExitOK && policyData(d)["cleared"] == float64(1), "clear key: %d %v", c, d)
	c, d = h.result("policy", "override", "clear", "--all", "--reason", "done")
	policyCheck(t, c == ExitOK && policyData(d)["cleared"] == float64(3), "clear all: %d %v", c, d)
}

func TestPolicyOverrideStatusHumanOutput(t *testing.T) {
	h := policyOverrideHarness(t)
	h.result("policy", "override", "set", "--worker-kind", "claude", "--max-concurrent", "profile:profile-a=1", "--until", "+10m", "--reason", "fixture")
	if code := h.run("policy", "override", "status", "--include-expired"); code != ExitOK {
		t.Fatalf("status exit %d: %s", code, h.stderr.String())
	}
	out := h.stdout.String()
	if !strings.Contains(out, "worker_kind=claude") || !strings.Contains(out, "max_concurrent:profile:profile-a=1") || !strings.Contains(out, "reason=\"fixture\"") ||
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
		{"bad profile key", store.CodePolicyRefused, ExitRefused, []string{"--max-concurrent", "profile:bad/name=1", "--until", "+1m", "--reason", "x"}},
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

// policyFleetHarness returns a coordinator whose ssh to remote-a has a real
// shell parse the command and runs it on a second store; remote-b is down.
func policyFleetHarness(t *testing.T) *harness {
	h, a := policyOverrideHarness(t), policyOverrideHarness(t)
	a.at = clock.Add(time.Minute) // shows which host resolves +DURATION
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		switch {
		case name == "herdr" && args[0] == "machine":
			return []byte(`[{"label":"remote-a","enabled":true},{"label":"remote-b","enabled":true}]`), nil
		case name == "herdr" && args[0] == "agent":
			return []byte(`{"result":{"agents":[]}}`), nil
		case name == "ssh" && args[len(args)-2] == "remote-a":
			_, line, _ := strings.Cut(args[len(args)-1], "exec herdarchy ")
			argv, _ := exec.Command("sh", "-c", `printf '%s\0' `+line).Output()
			if code := a.run(strings.Split(strings.TrimSuffix(string(argv), "\x00"), "\x00")...); code != ExitOK {
				return a.stdout.Bytes(), &command.ExitError{Name: "ssh", Code: code}
			}
			return a.stdout.Bytes(), nil
		case name == "ssh":
			return nil, &command.ExitError{Name: "ssh", Code: 255, Stderr: "Connection timed out"}
		}
		return nil, nil
	}
	return h
}

func TestPolicyOverrideFleet(t *testing.T) {
	h := policyFleetHarness(t)
	reason := `it's "quoted"; $(exit 1) & more`
	for _, tc := range []struct {
		want  string
		code  int
		flags []string
	}{{"remote-a=ok", ExitOK, []string{"--machine", "remote-a"}}, {"local=ok remote-a=ok remote-b=ssh_timeout", ExitTempFail, []string{"--remotes"}}} {
		for _, args := range [][]string{{"set", "--worker-kind", "codex", "--until", "+10m", "--reason", reason}, {"status"}, {"clear", "--key", "worker_kind", "--reason", reason}} {
			code := h.run(slices.Concat([]string{"policy", "override"}, args, tc.flags, []string{"--json"})...)
			var doc struct {
				Data struct{ Hosts []policyHostResult }
			}
			policyCheck(t, json.Unmarshal(h.stdout.Bytes(), &doc) == nil, "%v: %s", args, h.stdout.String())
			var got []string
			for _, host := range doc.Data.Hosts {
				got = append(got, host.Machine+"="+cmp.Or(host.ErrorCode, "ok"))
				var d struct {
					policyOverrideData
					Cleared int
				}
				_ = json.Unmarshal(host.Data, &d)
				policyCheck(t, !host.OK || d.Cleared == 1 || len(d.Overrides) == 1 && d.Overrides[0].Reason == reason && d.Overrides[0].ExpiresAt == "2030-01-01T09:10:00Z", "%v on %s: %s", args, host.Machine, host.Data)
			}
			policyCheck(t, code == tc.code && strings.Join(got, " ") == tc.want, "%v: exit %d, hosts %v", args, code, got)
		}
	}
	calls := len(h.runner.Calls())
	for _, flags := range [][]string{{"--machine", "remote-a", "--remotes"}, {"--machine", "remote-a", "--resume-blocked"}, {"--remotes", "--reason", " "}} {
		c, d := h.result(append([]string{"policy", "override", "set", "--worker-kind", "codex", "--until", "+10m", "--reason", "x"}, flags...)...)
		assertError(t, c, d, ExitError, "invalid_invocation")
	}
	c, d := h.result("policy", "override", "clear", "--key", "unknown", "--reason", "x", "--remotes")
	assertError(t, c, d, ExitRefused, store.CodePolicyRefused)
	policyCheck(t, len(h.runner.Calls()) == calls, "an invalid invocation reached a host")
}

func TestStatusAndPatrolShowActiveOverrides(t *testing.T) {
	h := policyFleetHarness(t)
	h.run("policy", "override", "set", "--worker-kind", "codex", "--max-concurrent", "profile:profile-a=1", "--until", "+10m", "--reason", "fixture", "--remotes")
	const want = "worker_kind=codex until 2030-01-01T09:10:00Z"
	for _, active := range []bool{true, false} {
		for args, n := range map[string]int{"status": 1, "status --json": 1, "policy override status --remotes": 2, "patrol --local-snapshot": 1, "patrol --dry-run": 2, "patrol --dry-run --json": 2} {
			h.run(strings.Fields(args)...)
			out := h.stdout.String()
			got := strings.Count(out, want) + strings.Count(out, `"value":"codex"`) + strings.Count(out, "worker_kind=codex reason=")
			profileVisible := strings.Contains(out, "max_concurrent:profile:profile-a=1") || strings.Contains(out, `"key":"max_concurrent:profile:profile-a"`)
			wantProfile := active || args == "policy override status --remotes" || args == "patrol --dry-run" || args == "patrol --dry-run --json"
			policyCheck(t, active && got == n && profileVisible || !active && got < n && profileVisible == wantProfile && !strings.Contains(out, `"policy_overrides":[]`), "%s (active %t): %d in %s", args, active, got, out)
		}
		h.at = clock.Add(10 * time.Minute) // only the coordinator's overrides expire
	}
}

func TestPolicyOverrideResumeBlocked(t *testing.T) {
	h := policyOverrideHarness(t)
	quota := func(subject, kind string) store.PatrolNoticeInput {
		return store.PatrolNoticeInput{EpisodeKey: subject, Machine: "local", Kind: kind, Subject: subject, Body: "x"}
	}
	open := []store.PatrolNoticeInput{quota("lead-quota", "api_quota_limit"), quota("w-quota", "api_quota_limit"), quota("lead-error", "api_error"), quota("lead-closed", "api_quota_limit")}
	h.storeWrite(func(tx *store.Tx) error {
		for _, role := range []string{"lead-quota", "lead-error", "lead-closed", "lead-resolved", "w-quota"} {
			tier := map[bool]string{true: store.TierLead, false: store.TierWorker}[role[0] == 'l']
			if _, err := tx.RegisterRole(store.RoleRecord{Role: role, ParentRole: store.Meta, Tier: tier, Machine: "local", PaneID: "p-" + role, AgentKind: "codex"}); err != nil {
				return err
			}
		}
		if _, err := tx.CollectRole("lead-closed", true, true); err != nil {
			return err
		}
		if _, err := tx.SyncPatrolNotices("", append(open, quota("lead-resolved", "api_quota_limit")), nil); err != nil {
			return err
		}
		_, err := tx.SyncPatrolNotices("", open, nil)
		return err
	})
	prompted := ""
	h.runner.Handle = func(_ string, args []string) ([]byte, error) {
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[{"name":"lead-quota","agent":"codex","pane_id":"p-lead-quota","agent_status":"idle"}]}}`), nil
		case "pane read":
			return []byte(testCodexIdlePane), nil
		case "agent prompt":
			prompted += args[2]
		}
		return nil, nil
	}
	for _, tc := range []struct{ flag, notes, prompted string }{{"--json", "", ""}, {"--resume-blocked", "lead-quota:1", "p-lead-quota"}} {
		h.run("policy", "override", "set", "--worker-kind", "claude", "--until", "+10m", "--reason", "fixture", tc.flag)
		notes := strings.Join(h.rows(`SELECT recipient||':'||wakes FROM messages WHERE sender='meta'`), ",")
		policyCheck(t, notes == tc.notes && prompted == tc.prompted, "%s: notes %q, prompted %q", tc.flag, notes, prompted)
	}
}
