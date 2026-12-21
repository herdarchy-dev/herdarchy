package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const (
	neverStartedPRHead = "0123456789abcdef0123456789abcdef01234567"
	neverStartedPRURL  = "https://github.com/example-org/example-repo/pull/17"
	neverStartedJobURL = "https://github.com/example-org/example-repo/actions/runs/456/job/123"
)

func TestEvidencePRAcceptsNeverStartedCheckOnlyWithLocalSignoff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	setNeverStartedPRRunner(h, `{"runner_id":0,"steps":[]}`)

	code, doc := evidencePRResult(h, "evidence", "pr", "17", "--repo", "example-org/example-repo", "--never-started-signoff-context", "signoff/local")
	if code != ExitOK || doc == nil || doc["outcome"] != "ok" {
		t.Fatalf("evidence pr: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
	}
	data := doc["data"].(map[string]any)
	summary := data["summary"].(string)
	for _, want := range []string{"accepted as never started", "runner_id=0", "no steps", "signoff/local=SUCCESS"} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary %q does not explain acceptance with %q", summary, want)
		}
	}
	if !containsCommand(h.commands(), "gh api repos/example-org/example-repo/actions/jobs/123") {
		t.Fatalf("Actions jobs API was not queried: %v", h.commands())
	}
}

func TestEvidencePRRefusesNeverStartedCheckWithoutSuccessfulSignoff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		rollupRow string
	}{
		{name: "missing", rollupRow: ""},
		{name: "failed", rollupRow: `,{"__typename":"StatusContext","context":"signoff/local","state":"FAILURE"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.config(soloConfig)
			h.init("solo")
			setNeverStartedPRRunnerWithRows(h, `{"runner_id":0,"steps":[]}`, tc.rollupRow)

			code, doc := evidencePRResult(h, "evidence", "pr", "17", "--repo", "example-org/example-repo", "--never-started-signoff-context", "signoff/local")
			if code != ExitRefused {
				t.Fatalf("expected refused result: exit=%d stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
			}
			assertError(t, code, doc, ExitRefused, "evidence_missing")
		})
	}
}

func TestEvidencePRNeverStartedSettingOffKeepsFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	setNeverStartedPRRunner(h, `{"runner_id":0,"steps":[]}`)

	code, doc := evidencePRResult(h, "evidence", "pr", "17", "--repo", "example-org/example-repo")
	if code != ExitRefused {
		t.Fatalf("expected refused result: exit=%d stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	assertError(t, code, doc, ExitRefused, "evidence_missing")
	for _, call := range h.commands() {
		if strings.Contains(call, "actions/jobs/") {
			t.Fatalf("setting off should not inspect jobs, got %v", h.commands())
		}
	}
}

func TestEvidencePRStartedFailedCheckRemainsFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	setNeverStartedPRRunner(h, `{"runner_id":42,"steps":[{"name":"test","status":"completed","conclusion":"failure"}]}`)

	code, doc := evidencePRResult(h, "evidence", "pr", "17", "--repo", "example-org/example-repo", "--never-started-signoff-context", "signoff/local")
	if code != ExitRefused {
		t.Fatalf("expected refused result: exit=%d stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	assertError(t, code, doc, ExitRefused, "evidence_missing")
}

func TestEvidencePRJobsAPIErrorFailsClosed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	setNeverStartedPRRunner(h, "")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "view" {
			return neverStartedPRView("", `,{"__typename":"StatusContext","context":"signoff/local","state":"SUCCESS"}`), nil
		}
		if name == "gh" && slices.Equal(args, []string{"api", "repos/example-org/example-repo/actions/jobs/123"}) {
			return nil, errors.New("not found")
		}
		return nil, fmt.Errorf("unexpected command: %s %v", name, args)
	}

	code, doc := evidencePRResult(h, "evidence", "pr", "17", "--repo", "example-org/example-repo", "--never-started-signoff-context", "signoff/local")
	if code != ExitRefused {
		t.Fatalf("expected refused result: exit=%d stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	assertError(t, code, doc, ExitRefused, "evidence_missing")
}

func setNeverStartedPRRunner(h *harness, job string) {
	setNeverStartedPRRunnerWithRows(h, job, `,{"__typename":"StatusContext","context":"signoff/local","state":"SUCCESS"}`)
}

func setNeverStartedPRRunnerWithRows(h *harness, job, rows string) {
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "view" {
			return neverStartedPRView(job, rows), nil
		}
		if name == "gh" && slices.Equal(args, []string{"api", "repos/example-org/example-repo/actions/jobs/123"}) {
			if job == "" {
				return nil, errors.New("not found")
			}
			return []byte(`{"id":123,"head_sha":"` + neverStartedPRHead + `",` + strings.TrimPrefix(job, "{")), nil
		}
		return nil, fmt.Errorf("unexpected command: %s %v", name, args)
	}
}

func neverStartedPRView(_ string, rows string) []byte {
	return []byte(`{"number":17,"url":"` + neverStartedPRURL + `","state":"OPEN","headRefOID":"` + neverStartedPRHead + `","mergeStateStatus":"CLEAN","statusCheckRollup":[{"__typename":"CheckRun","name":"CI/path-filter","status":"COMPLETED","conclusion":"FAILURE","detailsUrl":"` + neverStartedJobURL + `"}` + rows + `]}`)
}

func containsCommand(commands []string, want string) bool {
	for _, got := range commands {
		if got == want {
			return true
		}
	}
	return false
}

func evidencePRResult(h *harness, args ...string) (int, map[string]any) {
	h.t.Helper()
	code := h.run(append(args, "--json")...)
	if h.stdout.Len() == 0 {
		return code, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		h.t.Fatalf("%v: stdout is not one JSON document: %v\n%s", args, err, h.stdout.String())
	}
	return code, doc
}
