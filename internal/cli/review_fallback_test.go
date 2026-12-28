package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const reviewFallbackAccept = `{"verdict":"ACCEPT","deletion_opportunity":"None","findings":[]}`

func newReviewFallbackHarness(t *testing.T, configure func(root string) string) (*harness, string, string) {
	t.Helper()
	h := newHarness(t)
	root := filepath.Dir(h.configHome)
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, repo, "init", "-b", "main")
	runRealGit(t, repo, "config", "user.name", "Test")
	runRealGit(t, repo, "config", "user.email", "test@example.invalid")
	runRealGit(t, repo, "config", "commit.gpgsign", "false")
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
	runRealGit(t, repo, "commit", "-m", "change", "-m", "Co-authored-by: Author <antigravity@google.com>")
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

func writeReviewProfileStub(t *testing.T, root, name, marker, stdout, stderr string, exitCode int) string {
	t.Helper()
	path := filepath.Join(root, name)
	var script strings.Builder
	script.WriteString("#!/bin/sh\n")
	if marker != "" {
		script.WriteString("printf 'called\\n' >> '")
		script.WriteString(strings.ReplaceAll(marker, "'", "'\\''"))
		script.WriteString("'\n")
	}
	if stderr != "" {
		script.WriteString("printf '%s\\n' '")
		script.WriteString(strings.ReplaceAll(stderr, "'", "'\\''"))
		script.WriteString("' >&2\n")
	}
	if stdout != "" {
		script.WriteString("printf '%s\\n' '")
		script.WriteString(strings.ReplaceAll(stdout, "'", "'\\''"))
		script.WriteString("'\n")
	}
	script.WriteString(fmt.Sprintf("exit %d\n", exitCode))
	if err := os.WriteFile(path, []byte(script.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func reviewProfileBlock(name, backend, command string) string {
	return fmt.Sprintf("\n[review.profiles.%s]\nbackend = %q\ncommand = %q\n", name, backend, command)
}

func markerWasCalled(t *testing.T, path string) bool {
	t.Helper()
	contents, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(contents), "called")
}

func TestReviewProfileOrderUsageLimitFallback(t *testing.T) {
	for _, tc := range []struct{ name, message, reason string }{
		{"429", "HTTP 429 rate limit exceeded", "HTTP 429 rate limit"},
		{"usage banner", "You've hit your usage limit.", "usage limit reached"},
	} {
		t.Run("fallback respects family and order boundaries: "+tc.name, func(t *testing.T) {
			h, repo, root := newReviewFallbackHarness(t, func(root string) string {
				same := writeReviewProfileStub(t, root, "same-family", filepath.Join(root, "same.called"), "", "", 0)
				limited := writeReviewProfileStub(t, root, "limited", filepath.Join(root, "limited.called"), "", tc.message, 1)
				winner := writeReviewProfileStub(t, root, "winner", filepath.Join(root, "winner.called"), reviewFallbackAccept, "", 0)
				unlisted := writeReviewProfileStub(t, root, "unlisted", filepath.Join(root, "unlisted.called"), "", "", 0)
				return "\n[review]\nrequire_different_family = true\nprofile_order = [\"same-family\", \"limited\", \"winner\"]\n" +
					reviewProfileBlock("same-family", "agy", same) +
					reviewProfileBlock("limited", "claude", limited) +
					reviewProfileBlock("winner", "codex", winner) +
					reviewProfileBlock("unlisted", "agy", unlisted)
			})
			code, doc := h.result("review", "--cwd", repo, "--base", "main", "--criteria-text", "Review the committed change")
			if code != ExitOK || doc["outcome"] != "ok" {
				t.Fatalf("fallback review failed: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
			}
			reviewData := doc["data"].(map[string]any)["review"].(map[string]any)
			if reviewData["backend"] != "codex" {
				t.Fatalf("stored backend = %v, want codex", reviewData["backend"])
			}
			if markerWasCalled(t, filepath.Join(root, "same.called")) || markerWasCalled(t, filepath.Join(root, "unlisted.called")) {
				t.Fatal("same-family or unlisted profile was invoked")
			}
			if !markerWasCalled(t, filepath.Join(root, "limited.called")) || !markerWasCalled(t, filepath.Join(root, "winner.called")) {
				t.Fatal("expected limited and next eligible profiles to run")
			}
			want := `profile "limited" skipped after ` + tc.reason + `; trying next profile "winner"`
			if !strings.Contains(h.stderr.String(), want) {
				t.Fatalf("fallback diagnostics %q missing %q", h.stderr.String(), want)
			}
		})
	}

	t.Run("explicit profile does not fall back", func(t *testing.T) {
		h, repo, root := newReviewFallbackHarness(t, func(root string) string {
			limited := writeReviewProfileStub(t, root, "limited", filepath.Join(root, "limited.called"), "", "HTTP 429 rate limit exceeded", 1)
			winner := writeReviewProfileStub(t, root, "winner", filepath.Join(root, "winner.called"), reviewFallbackAccept, "", 0)
			return "\n[review]\nprofile_order = [\"limited\", \"winner\"]\n" +
				reviewProfileBlock("limited", "claude", limited) + reviewProfileBlock("winner", "codex", winner)
		})
		code, doc := h.result("review", "--profile", "limited", "--cwd", repo, "--base", "main", "--criteria-text", "Review the committed change")
		assertError(t, code, doc, ExitTempFail, "review_backend_unavailable")
		if markerWasCalled(t, filepath.Join(root, "winner.called")) || strings.Contains(h.stderr.String(), "trying next profile") {
			t.Fatal("explicit --profile unexpectedly fell back")
		}
	})

	t.Run("explicit backend does not fall back", func(t *testing.T) {
		h, repo, root := newReviewFallbackHarness(t, func(root string) string {
			limited := writeReviewProfileStub(t, root, "backend-limited", filepath.Join(root, "backend-limited.called"), "", "HTTP 429 rate limit exceeded", 1)
			winner := writeReviewProfileStub(t, root, "winner", filepath.Join(root, "winner.called"), reviewFallbackAccept, "", 0)
			return "\n[review]\nprofile_order = [\"winner\"]\n\n[review.claude]\ncommand = " + fmt.Sprintf("%q\n", limited) +
				reviewProfileBlock("winner", "codex", winner)
		})
		code, doc := h.result("review", "--backend", "claude", "--cwd", repo, "--base", "main", "--criteria-text", "Review the committed change")
		assertError(t, code, doc, ExitTempFail, "review_backend_unavailable")
		if markerWasCalled(t, filepath.Join(root, "winner.called")) || strings.Contains(h.stderr.String(), "trying next profile") {
			t.Fatal("explicit --backend unexpectedly fell back")
		}
	})

	t.Run("non usage failure stops the order", func(t *testing.T) {
		h, repo, root := newReviewFallbackHarness(t, func(root string) string {
			invalid := writeReviewProfileStub(t, root, "invalid", filepath.Join(root, "invalid.called"), "", "invalid reviewer configuration", 1)
			winner := writeReviewProfileStub(t, root, "winner", filepath.Join(root, "winner.called"), reviewFallbackAccept, "", 0)
			return "\n[review]\nprofile_order = [\"invalid\", \"winner\"]\n" +
				reviewProfileBlock("invalid", "claude", invalid) + reviewProfileBlock("winner", "codex", winner)
		})
		code, doc := h.result("review", "--cwd", repo, "--base", "main", "--criteria-text", "Review the committed change")
		assertError(t, code, doc, ExitError, "review_failed")
		if markerWasCalled(t, filepath.Join(root, "winner.called")) {
			t.Fatal("non usage failure unexpectedly fell back")
		}
	})

	t.Run("reject verdict stops the order", func(t *testing.T) {
		h, repo, root := newReviewFallbackHarness(t, func(root string) string {
			reject := `{"verdict":"REJECT","deletion_opportunity":"Fix issue","findings":[{"severity":"blocker","location":"app.go:2","impact":"fixture rejection","evidence":"fixture"}]}`
			first := writeReviewProfileStub(t, root, "reject", filepath.Join(root, "reject.called"), reject, "", 0)
			winner := writeReviewProfileStub(t, root, "winner", filepath.Join(root, "winner.called"), reviewFallbackAccept, "", 0)
			return "\n[review]\nprofile_order = [\"reject\", \"winner\"]\n" +
				reviewProfileBlock("reject", "codex", first) + reviewProfileBlock("winner", "claude", winner)
		})
		code, doc := h.result("review", "--cwd", repo, "--base", "main", "--criteria-text", "Review the committed change")
		errInfo, _ := doc["error"].(map[string]any)
		if code != ExitRefused || errInfo == nil || errInfo["code"] != store.CodeReviewRejected {
			t.Fatalf("REJECT result: exit=%d doc=%v", code, doc)
		}
		if markerWasCalled(t, filepath.Join(root, "winner.called")) {
			t.Fatal("REJECT verdict unexpectedly fell back")
		}
	})

	t.Run("all eligible profiles exhausted", func(t *testing.T) {
		h, repo, root := newReviewFallbackHarness(t, func(root string) string {
			first := writeReviewProfileStub(t, root, "first", filepath.Join(root, "first.called"), "", "HTTP 429 rate limit exceeded", 1)
			second := writeReviewProfileStub(t, root, "second", filepath.Join(root, "second.called"), "", "quota exceeded", 1)
			same := writeReviewProfileStub(t, root, "same-family", filepath.Join(root, "same.called"), "", "", 0)
			return "\n[review]\nrequire_different_family = true\nprofile_order = [\"same-family\", \"first\", \"second\"]\n" +
				reviewProfileBlock("same-family", "agy", same) +
				reviewProfileBlock("first", "claude", first) + reviewProfileBlock("second", "codex", second)
		})
		code, doc := h.result("review", "--cwd", repo, "--base", "main", "--criteria-text", "Review the committed change")
		assertError(t, code, doc, ExitTempFail, "review_backend_unavailable")
		message := doc["error"].(map[string]any)["message"].(string)
		for _, want := range []string{"first (HTTP 429 rate limit)", "second (quota exhausted)"} {
			if !strings.Contains(message, want) {
				t.Fatalf("exhaustion message %q missing %q", message, want)
			}
		}
		if strings.Contains(message, "same-family") || markerWasCalled(t, filepath.Join(root, "same.called")) {
			t.Fatal("same-family profile was included in exhaustion or invoked")
		}
	})
}
