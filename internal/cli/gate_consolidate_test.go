package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestGateBashConsolidatedRules(t *testing.T) {
	t.Parallel()
	newGateHarness := func(t *testing.T) *harness {
		t.Helper()
		h := newHarness(t)
		h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
		h.config(soloConfig)
		h.init("solo")
		return h
	}

	t.Run("herdarchy uses configured policy and state", func(t *testing.T) {
		h := newGateHarness(t)
		for cmd, want := range map[string]int{
			`XDG_CONFIG_HOME=/tmp/test herdarchy review`:                       ExitRefused,
			`env XDG_STATE_HOME="$temp" ./bin/herdarchy gate bash`:             ExitRefused,
			`export XDG_CONFIG_HOME=/tmp/test; command herdarchy review`:       ExitRefused,
			`bash -c 'XDG_STATE_HOME=/tmp/test herdarchy review'`:              ExitRefused,
			`bash -c "XDG_STATE_HOME=$tmp herdarchy review"`:                   ExitRefused,
			`XDG_STATE_HOME=/tmp/x "$PWD/bin/herdarchy" review`:                ExitRefused,
			`(export XDG_STATE_HOME=/tmp/x; go test ./...); herdarchy version`: ExitOK,
			`XDG_STATE_HOME=/tmp/test go test ./... && herdarchy version`:      ExitOK,
			`XDG_CONFIG_HOME=/tmp/test go test ./cmd/herdarchy`:                ExitOK,
			`echo 'XDG_CONFIG_HOME=/tmp/test herdarchy review'`:                ExitOK,
		} {
			if got := h.run("gate", "bash", "--command", cmd); got != want {
				t.Errorf("%s: exit %d, want %d", cmd, got, want)
			}
		}
		h.env["HERDARCHY_INTERNAL"] = "1"
		if h.run("gate", "bash", "--command", "XDG_STATE_HOME=/tmp/test herdarchy review") != ExitOK {
			t.Fatal(h.stderr.String())
		}
	})

	t.Run("manual herdr tab rename and set-title refused unless internal or inert", func(t *testing.T) {
		t.Parallel()
		h := newGateHarness(t)
		for _, host := range []string{hostClaude, hostCodex, hostAgy} {
			for _, cmd := range []string{
				"herdr tab rename w1:t1 manual",
				"herdr tab set-title w1:t1 manual",
				"/usr/local/bin/herdr tab rename w1:t1 manual",
			} {
				code := h.run("gate", "bash", "--host", host, "--command", cmd)
				if host == hostAgy && code != ExitOK {
					t.Fatalf("agy exit=%d, want 0", code)
				}
				if host != hostAgy && code != ExitRefused {
					t.Fatalf("host=%s cmd=%q exit=%d, want %d", host, cmd, code, ExitRefused)
				}
			}
		}
		code, doc := h.result("gate", "bash", "--command", "echo 'herdr tab rename w1:t1 demo'")
		if code != ExitOK || doc["outcome"] != "ok" {
			t.Fatalf("inert echo should be allowed: exit=%d doc=%v", code, doc)
		}
		h.env["HERDARCHY_INTERNAL"] = "1"
		code, doc = h.result("gate", "bash", "--command", "herdr tab rename w1:t1 internal")
		if code != ExitOK || doc["outcome"] != "ok" {
			t.Fatalf("internal tab rename should be allowed: exit=%d doc=%v", code, doc)
		}
	})

	t.Run("inline gh body rejects literal newline and local absolute paths", func(t *testing.T) {
		t.Parallel()
		h := newGateHarness(t)
		refused := []string{
			`gh pr edit 12 --body "first\nsecond"`,
			`gh -R owner/repo pr edit 12 --body "first\nsecond"`,
			`gh issue create --title "Demo" -b 'line1\nline2'`,
			`gh pr comment 12 --body "see /Users/alice/work/main.go"`,
			`/usr/local/bin/gh issue comment 12 --body "see /home/bob/work/main.go"`,
			`gh pr comment 12 --body /Users/alice/work/main.go`,
			`gh issue create --title Demo -b /home/bob/work/main.go`,
			`gh pr --repo owner/repo comment 12 --body /Users/alice/work/main.go`,
			`gh --repo owner/repo pr comment 12 --body /Users/alice/work/main.go`,
			`gh issue -R owner/repo create --body=/home/bob/work/main.go`,
			`gh -R owner/repo pr comment 12 --body /Users/alice/work/main.go`,
			`gh pr -R owner/repo comment 12 --body /Users/alice/work/main.go`,
			`gh pr --hostname example.test comment 12 --body /Users/alice/work/main.go`,
			`echo ready; gh pr comment 12 --body /Users/alice/work/main.go`,
			`echo ready && gh pr comment 12 --body /Users/alice/work/main.go`,
			`echo ready | gh pr comment 12 --body /Users/alice/work/main.go`,
			"echo ready\ngh pr comment 12 --body /Users/alice/work/main.go",
			`gh pr --repo=owner/repo comment 12 --body /Users/alice/work/main.go`,
			`gh pr edit 12 -b=/Users/alice/work/main.go`,
		}
		for _, cmd := range refused {
			code, doc := h.result("gate", "bash", "--command", cmd)
			assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
		}
		bodyFile := filepath.Join(t.TempDir(), "comment.md")
		if err := os.WriteFile(bodyFile, []byte("Updated cmd/app/main.go\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		allowed := []string{
			`gh pr edit 12 --body "Short single-line summary"`,
			`gh issue comment 12 --body "Updated cmd/app/main.go"`,
			`gh pr comment 12 --body cmd/app/main.go`,
			`gh pr comment 12 --body-file ` + bodyFile,
		}
		for _, cmd := range allowed {
			code, doc := h.result("gate", "bash", "--command", cmd)
			if code != ExitOK || doc["outcome"] != "ok" {
				t.Fatalf("clean inline gh body should be allowed: cmd=%q exit=%d doc=%v", cmd, code, doc)
			}
		}
	})

	t.Run("extended git hook bypass patterns refused while inert search allowed", func(t *testing.T) {
		t.Parallel()
		h := newGateHarness(t)
		refused := []string{
			"PREK_SKIP=lint git commit -m demo",
			"SKIP=lint git commit -m demo",
			"SKIP=lint pre-commit run",
			"export SKIP=lint",
			"git config --edit",
			"git config -e",
			"git config edit",
			"git -c hook.pre-commit=/bin/true commit -m demo",
			"git --config-env=hook.pre-commit=OVERRIDE push origin feat/x",
			"git push --no-ver origin feat/x",
			"GIT_CONFIG=/tmp/empty git commit -m demo",
			"git \\\ncommit --no-verify -m demo",
		}
		for _, cmd := range refused {
			code, doc := h.result("gate", "bash", "--command", cmd)
			assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
		}
		allowed := []string{
			"rg 'PREK_SKIP=' internal/",
			"git config --get core.hooksPath",
		}
		for _, cmd := range allowed {
			code, doc := h.result("gate", "bash", "--command", cmd)
			if code != ExitOK || doc["outcome"] != "ok" {
				t.Fatalf("read-only command should be allowed: cmd=%q exit=%d doc=%v", cmd, code, doc)
			}
		}
	})
}
