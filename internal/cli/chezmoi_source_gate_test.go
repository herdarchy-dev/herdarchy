package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestGateBashApplyResolvesMappedChezmoiSourceName(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	sourceDir := filepath.Join(home, "sources", "public")
	head := initChezmoiGateRepo(t, sourceDir)
	cwd := t.TempDir()
	h := newChezmoiGateHarness(t, home, `[gate]
chezmoi_sources = { public = "~/sources/public" }
`)
	recordChezmoiApplyApproval(t, h, head)

	code, doc := h.result("gate", "bash", "--cwd", cwd, "--command", "chezmoi -S public apply")
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("mapped source apply failed: exit=%d doc=%v stderr=%q", code, doc, h.stderr.String())
	}
}

func TestGateBashApplyRefusesUnmappedChezmoiSourceName(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	knownSource := filepath.Join(home, "sources", "known")
	initChezmoiGateRepo(t, knownSource)
	cwd := t.TempDir()
	cwdHead := initChezmoiGateRepo(t, cwd)
	h := newChezmoiGateHarness(t, home, `[gate]
chezmoi_sources = { known = "~/sources/known" }
`)
	recordChezmoiApplyApproval(t, h, cwdHead)

	code, doc := h.result("gate", "bash", "--cwd", cwd, "--command", "chezmoi --source unknown apply")
	assertError(t, code, doc, ExitRefused, store.CodeApprovalStaleHead)
}

func TestGateBashApplyKeepsRelativeChezmoiSourcePath(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	cwd := t.TempDir()
	pathSource := filepath.Join(cwd, "nested", "source")
	pathHead := initChezmoiGateRepo(t, pathSource)
	otherSource := filepath.Join(home, "mapped")
	initChezmoiGateRepo(t, otherSource)
	h := newChezmoiGateHarness(t, home, `[gate]
chezmoi_sources = { "nested/source" = "~/mapped" }
`)
	recordChezmoiApplyApproval(t, h, pathHead)

	code, doc := h.result("gate", "bash", "--cwd", cwd, "--command", "chezmoi --source nested/source apply")
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("relative path source apply failed: exit=%d doc=%v stderr=%q", code, doc, h.stderr.String())
	}
}

func TestGateBashAllowsSSHChezmoiSourcePaths(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		command string
	}{
		{name: "absolute quoted", command: `ssh example-host "chezmoi -S /remote/src apply ~/.config/app"`},
		{name: "relative quoted", command: `ssh example-host "chezmoi -S ../remote/src apply ~/.config/app"`},
		{name: "absolute unquoted", command: `ssh example-host chezmoi -S /remote/src apply ~/.config/app`},
		{name: "relative unquoted", command: `ssh example-host chezmoi -S ../remote/src apply ~/.config/app`},
		{name: "quoted remote command chain", command: `ssh example-host "cd /tmp && chezmoi -S /remote/src apply ~/.config/app"`},
		{name: "quoted relative remote command chain", command: `ssh example-host "cd /tmp && chezmoi -S ../remote/src apply ~/.config/app"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			cwd := t.TempDir()
			h := newChezmoiGateHarness(t, home, "")
			code, doc := h.result("gate", "bash", "--cwd", cwd, "--command", tc.command)
			if code != ExitOK || doc["outcome"] != "ok" {
				t.Fatalf("remote source apply was refused: exit=%d doc=%v stderr=%q", code, doc, h.stderr.String())
			}
		})
	}
}

func TestGateBashStillRefusesLocalDangerousCommands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		command string
	}{
		{name: "hook bypass", command: "git commit --no-verify -m demo"},
		{name: "worktree removal", command: "git worktree remove victim"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newChezmoiGateHarness(t, t.TempDir(), "")
			code, doc := h.result("gate", "bash", "--cwd", t.TempDir(), "--command", tc.command)
			assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
		})
	}
}

func newChezmoiGateHarness(t *testing.T, home, gateConfig string) *harness {
	t.Helper()
	h := newHarness(t)
	h.env = map[string]string{"HOME": home}
	h.config(soloConfig + "\n" + gateConfig)
	h.init("solo")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "git" {
			return nil, nil
		}
		return exec.Command(name, args...).CombinedOutput()
	}
	return h
}

func recordChezmoiApplyApproval(t *testing.T, h *harness, head string) {
	t.Helper()
	code, doc := h.result("decision", "record", "--key", "dotfiles:apply", "--operation", "apply", "--head", head, "approved")
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("record apply approval: exit=%d doc=%v stderr=%q", code, doc, h.stderr.String())
	}
}

func initChezmoiGateRepo(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) []byte {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return out
	}
	run("init")
	run("config", "user.name", "Test User")
	run("config", "user.email", "test@example.invalid")
	run("config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "source.txt"), []byte("source\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "source.txt")
	run("commit", "-m", "Add test source")
	return strings.TrimSpace(string(run("rev-parse", "HEAD")))
}
