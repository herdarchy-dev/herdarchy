package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const (
	reviewFallbackAccept = `{"verdict":"ACCEPT","deletion_opportunity":"None","findings":[]}`
	reviewFallbackReject = `{"verdict":"REJECT","deletion_opportunity":"Fix issue","findings":[{"severity":"blocker","location":"app.go:2","impact":"rate limit handling is broken","evidence":"review finding"}]}`
)

func newReviewFallbackHarness(t *testing.T, configure func(string) string) (*harness, string, string) {
	t.Helper()
	h := newHarness(t)
	root, repo := filepath.Dir(h.configHome), filepath.Join(filepath.Dir(h.configHome), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-b", "main"}, {"config", "user.name", "Test"}, {"config", "user.email", "test@example.invalid"}, {"config", "commit.gpgsign", "false"},
	} {
		runRealGit(t, repo, args...)
	}
	if err := os.WriteFile(filepath.Join(repo, "app.go"), []byte("package app\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, repo, "add", "app.go")
	runRealGit(t, repo, "commit", "-m", "initial")
	runRealGit(t, repo, "checkout", "-b", "feature")
	if err := os.WriteFile(filepath.Join(repo, "app.go"), []byte("package app\nfunc Changed() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, repo, "add", "app.go")
	runRealGit(t, repo, "commit", "-m", "change", "-m", "Co-authored-by: Author <noreply@anthropic.com>")
	h.config(soloConfig + configure(root))
	h.init("solo")
	realExec := command.Exec{}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" {
			return []byte(`{"result":{"agents":[]}}`), nil
		}
		return realExec.Run(context.Background(), name, args...)
	}
	return h, repo, root
}

func writeReviewCommand(t *testing.T, root, name, stdout, stderr string, exit int) string {
	t.Helper()
	path := filepath.Join(root, name)
	script := "#!/bin/sh\nprintf 'called\\n' >> " + shellQuote(filepath.Join(root, name+".called")) +
		"\nprintf '%s\\n' " + shellQuote(stdout) + "\nprintf '%s\\n' " + shellQuote(stderr) +
		" >&2\n" + fmt.Sprintf("exit %d\n", exit)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func reviewProfile(t *testing.T, root, name, backend, stdout, stderr string, exit int) string {
	return fmt.Sprintf("\n[review.profiles.%s]\nbackend = %q\ncommand = %q\n", name, backend, writeReviewCommand(t, root, name, stdout, stderr, exit))
}

func runReviewFallback(t *testing.T, configure func(string) string, args ...string) (*harness, string, int, map[string]any) {
	t.Helper()
	h, repo, root := newReviewFallbackHarness(t, configure)
	code, doc := h.result(append([]string{"review", "--cwd", repo, "--base", "main", "--criteria-text", "Review the committed change"}, args...)...)
	return h, root, code, doc
}

func wasReviewProfileCalled(t *testing.T, root, name string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(root, name+".called"))
	return err == nil
}

func TestReviewProfileOrderUsageLimitFallback(t *testing.T) {
	h, root, code, doc := runReviewFallback(t, func(root string) string {
		return "\n[review]\nrequire_different_family = true\nprofile_order = [\"same-family\", \"limited\", \"winner\"]\n" +
			reviewProfile(t, root, "same-family", "claude", reviewFallbackAccept, "", 0) +
			reviewProfile(t, root, "limited", "agy", `{"status":"ERROR","error":"RESOURCE_EXHAUSTED (code 429): limited"}`, "", 0) +
			reviewProfile(t, root, "winner", "codex", reviewFallbackAccept, "", 0) +
			reviewProfile(t, root, "unlisted", "codex", reviewFallbackAccept, "", 0)
	})
	if code != ExitOK || doc["outcome"] != "ok" || doc["data"].(map[string]any)["review"].(map[string]any)["backend"] != "codex" {
		t.Fatalf("fallback review: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
	}
	if wasReviewProfileCalled(t, root, "same-family") || wasReviewProfileCalled(t, root, "unlisted") ||
		!wasReviewProfileCalled(t, root, "limited") || !wasReviewProfileCalled(t, root, "winner") {
		t.Fatal("profile_order or different-family boundary was not respected")
	}
	if !strings.Contains(h.stderr.String(), `profile "same-family" skipped: its reviewer family matches`) ||
		!strings.Contains(h.stderr.String(), `profile "limited" skipped after usage limit reached; trying next profile "winner"`) {
		t.Fatalf("missing fallback diagnostic: %s", h.stderr.String())
	}
	entries, err := readProfileCooldowns(filepath.Join(h.stateHome, "herdarchy"), clock)
	if err != nil || !entries["limited"].Until.Equal(clock.Add(defaultProfileCooldown)) {
		t.Fatalf("usage limit cooldown=%v err=%v", entries, err)
	}
}

func TestReviewSkipsPausedAutomaticProfile(t *testing.T) {
	h, repo, root := newReviewFallbackHarness(t, func(root string) string {
		return "\n[review]\nprofile_order = [\"profile-a\", \"profile-b\"]\n" +
			reviewProfile(t, root, "profile-a", "codex", reviewFallbackAccept, "", 0) +
			reviewProfile(t, root, "profile-b", "codex", reviewFallbackAccept, "", 0)
	})
	stateRoot := filepath.Join(h.stateHome, "herdarchy")
	if err := updateProfileCooldown(stateRoot, "profile-a", &profileCooldown{Until: clock.Add(time.Hour)}, clock); err != nil {
		t.Fatal(err)
	}
	code, doc := h.result("review", "--cwd", repo, "--base", "main", "--criteria-text", "Review the committed change")
	if code != ExitOK || doc["data"].(map[string]any)["review"].(map[string]any)["backend"] != "codex" ||
		wasReviewProfileCalled(t, root, "profile-a") || !wasReviewProfileCalled(t, root, "profile-b") || !strings.Contains(h.stderr.String(), `profile "profile-a" skipped: paused until`) {
		t.Fatalf("paused profile selection: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
	}
}

func TestReviewExplicitChoiceDoesNotFallback(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"profile", []string{"--profile", "limited"}}, {"backend", []string{"--backend", "claude"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, root, code, doc := runReviewFallback(t, func(root string) string {
				if tc.name == "backend" {
					limited := writeReviewCommand(t, root, "limited", "", "HTTP 429 rate limit exceeded", 1)
					return "\n[review]\nprofile_order = [\"winner\"]\n[review.claude]\ncommand = " + fmt.Sprintf("%q\n", limited) +
						reviewProfile(t, root, "winner", "codex", reviewFallbackAccept, "", 0)
				}
				return "\n[review]\nprofile_order = [\"limited\", \"winner\"]\n" +
					reviewProfile(t, root, "limited", "claude", "", "HTTP 429 rate limit exceeded", 1) +
					reviewProfile(t, root, "winner", "codex", reviewFallbackAccept, "", 0)
			}, tc.args...)
			if assertError(t, code, doc, ExitTempFail, "review_backend_unavailable"); wasReviewProfileCalled(t, root, "winner") {
				t.Fatal("explicit choice unexpectedly fell back")
			}
		})
	}
}

func TestReviewNonLimitFailuresDoNotFallback(t *testing.T) {
	for _, tc := range []struct {
		name, backend, stdout, stderr, errorCode string
		exit, wantExit                           int
	}{
		{"connection failure", "claude", "", "connection refused", "review_backend_unavailable", 1, ExitTempFail},
		{"authentication failure", "claude", "", "HTTP 401 unauthorized", "review_backend_unavailable", 1, ExitTempFail},
		{"reject mentions rate limit", "codex", reviewFallbackReject, "", store.CodeReviewRejected, 0, ExitRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, root, code, doc := runReviewFallback(t, func(root string) string {
				return "\n[review]\nprofile_order = [\"failed\", \"winner\"]\n" +
					reviewProfile(t, root, "failed", tc.backend, tc.stdout, tc.stderr, tc.exit) +
					reviewProfile(t, root, "winner", "codex", reviewFallbackAccept, "", 0)
			})
			if code != tc.wantExit || doc["error"].(map[string]any)["code"] != tc.errorCode {
				t.Fatalf("exit=%d doc=%v", code, doc)
			}
			if wasReviewProfileCalled(t, root, "winner") {
				t.Fatal("non-usage failure unexpectedly fell back")
			}
		})
	}
}

func TestReviewOrderedProfilesExhausted(t *testing.T) {
	_, root, code, doc := runReviewFallback(t, func(root string) string {
		return "\n[review]\nrequire_different_family = true\nprofile_order = [\"same-family\", \"first\", \"second\"]\n" +
			reviewProfile(t, root, "same-family", "claude", reviewFallbackAccept, "", 0) +
			reviewProfile(t, root, "first", "agy", "", "HTTP 429 rate limit exceeded", 1) +
			reviewProfile(t, root, "second", "codex", "", "API Error: insufficient_quota", 1) +
			reviewProfile(t, root, "unlisted", "codex", reviewFallbackAccept, "", 0)
	})
	assertError(t, code, doc, ExitTempFail, "review_backend_unavailable")
	message := doc["error"].(map[string]any)["message"].(string)
	if !strings.Contains(message, "first (usage limit reached)") || !strings.Contains(message, "second (usage limit reached)") ||
		strings.Contains(message, "same-family") || wasReviewProfileCalled(t, root, "same-family") || wasReviewProfileCalled(t, root, "unlisted") {
		t.Fatalf("exhaustion boundary or diagnostic failure: %s", message)
	}
}
