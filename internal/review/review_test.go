package review

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestParseAndValidateResponse(t *testing.T) {
	okJSON := `{"verdict":"ACCEPT","deletion_opportunity":"None","findings":[{"severity":"advisory","location":"a.go:1","impact":"style","evidence":"naming"}]}`
	resp, err := ParseAndValidateResponse(okJSON)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.Verdict != store.VerdictAccept || len(resp.Findings) != 1 {
		t.Fatalf("unexpected response: %+v", resp)
	}

	cases := map[string]string{
		"accept with blocker":    `{"verdict":"ACCEPT","deletion_opportunity":"None","findings":[{"severity":"blocker","location":"a.go:1","impact":"bug","evidence":"x"}]}`,
		"reject without blocker": `{"verdict":"REJECT","deletion_opportunity":"None","findings":[{"severity":"advisory","location":"a.go:1","impact":"nit","evidence":"x"}]}`,
		"empty deletion":         `{"verdict":"ACCEPT","deletion_opportunity":"","findings":[]}`,
		"truncated marker":       `{"verdict":"ACCEPT","deletion_opportunity":"<truncated 100 bytes>","findings":[]}`,
		"unknown field":          `{"verdict":"ACCEPT","deletion_opportunity":"None","findings":[],"extra":1}`,
		"trailing tokens":        `{"verdict":"ACCEPT","deletion_opportunity":"None","findings":[]} {"extra":true}`,
		"bad severity":           `{"verdict":"REJECT","deletion_opportunity":"None","findings":[{"severity":"critical","location":"a.go:1","impact":"x","evidence":"y"}]}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseAndValidateResponse(raw); err == nil {
				t.Fatalf("expected error for %s, got nil", name)
			}
		})
	}
}

func TestParseAgyEnvelope(t *testing.T) {
	env := `{"status":"SUCCESS","structured_output":{"verdict":"ACCEPT","deletion_opportunity":"None","findings":[]}}`
	resp, err := ParseAgyEnvelope(env)
	if err != nil || resp.Verdict != store.VerdictAccept {
		t.Fatalf("unexpected result: resp=%+v err=%v", resp, err)
	}

	fallback := `{"status":"SUCCESS","response":"Result:\n{\"deletion_opportunity\":\"Remove unused x\",\"findings\":[{\"severity\":\"blocker\",\"location\":\"f.go:2\",\"impact\":\"leak\",\"evidence\":\"internal\"}],\"verdict\":\"REJECT\"}"}`
	resp, err = ParseAgyEnvelope(fallback)
	if err != nil || resp.Verdict != store.VerdictReject {
		t.Fatalf("unexpected fallback result: resp=%+v err=%v", resp, err)
	}

	streamNDJSON := "{\"event\":\"init\",\"conversation_id\":\"c1\"}\n{\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\",\"structured_output\":{\"verdict\":\"ACCEPT\",\"deletion_opportunity\":\"None\",\"findings\":[]}}}\n"
	resp, err = ParseAgyEnvelope(streamNDJSON)
	if err != nil || resp.Verdict != store.VerdictAccept {
		t.Fatalf("unexpected stream-json result: resp=%+v err=%v", resp, err)
	}

	if _, err := ParseAgyEnvelope(`{"status":"ERROR","error":"boom"}`); err == nil {
		t.Fatal("expected error for status=ERROR")
	}
}

func TestVisibilityRules(t *testing.T) {
	pub := []string{"github.com/herdarchy-dev/*", "owner/public-app"}
	priv := []string{"ghe.internal.example/*", "owner/dotfiles-private"}

	if IsPublicRepo("git@ghe.internal.example:team/secret.git", pub, priv) {
		t.Fatal("expected private GHE repo to be private")
	}
	if IsPublicRepo("https://github.com/owner/dotfiles-private.git", pub, priv) {
		t.Fatal("expected explicitly private repo to be private")
	}
	if !IsPublicRepo("git@github.com:herdarchy-dev/herdarchy.git", pub, priv) {
		t.Fatal("expected public rule match to be public")
	}
	// Specific public rule overrides broad private wildcard rule.
	if !IsPublicRepo("https://github.com/org/public-tool.git", []string{"github.com/org/public-tool"}, []string{"github.com/org/*"}) {
		t.Fatal("expected specific public rule to beat broad private wildcard")
	}
	if !IsPublicRepo("https://github.com/unknown/repo.git", pub, priv) {
		t.Fatal("expected unknown repo to default to public (fail-safe)")
	}
	if !IsPublicRepo("", pub, priv) {
		t.Fatal("expected empty remote URL to default to public (fail-safe)")
	}
}

func TestEvaluateHookGuard(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(repo, "main.go")
	outside := filepath.Join(tmp, "secret.txt")
	gitCfg := filepath.Join(repo, ".git", "config")
	escapeLink := filepath.Join(repo, "escape.txt")
	for _, f := range []string{inside, outside, gitCfg} {
		if err := os.WriteFile(f, []byte("data\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatal(err)
	}

	makePayload := func(tool, p string) []byte {
		b, _ := json.Marshal(map[string]any{
			"toolCall": map[string]any{
				"name": tool,
				"args": map[string]any{"Path": p},
			},
		})
		return b
	}

	if allow, reason := EvaluateHookGuard(repo, makePayload("read_file", inside)); !allow {
		t.Fatalf("expected inside file allowed, denied: %s", reason)
	}
	for name, payload := range map[string][]byte{
		"outside file":       makePayload("read_file", outside),
		"symlink escape":     makePayload("read_file", escapeLink),
		"git internals":      makePayload("read_file", gitCfg),
		"git uppercase path": makePayload("read_file", filepath.Join(repo, ".GIT", "config")),
		"relative path":      makePayload("read_file", "main.go"),
		"disallowed tool":    makePayload("run_command", inside),
		"bad json":           []byte(`{invalid`),
	} {
		t.Run(name, func(t *testing.T) {
			if allow, _ := EvaluateHookGuard(repo, payload); allow {
				t.Fatalf("expected %s to be denied", name)
			}
		})
	}
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestBuildPacketAndRangeDiff(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-b", "main")
	runGit(t, repo, "config", "user.name", "Test")
	runGit(t, repo, "config", "user.email", "test@example.invalid")
	runGit(t, repo, "config", "commit.gpgsign", "false")
	os.WriteFile(filepath.Join(repo, "app.go"), []byte("package app\n"), 0o644)
	runGit(t, repo, "add", "app.go")
	runGit(t, repo, "commit", "--no-verify", "-m", "initial commit")
	baseSHA := runGit(t, repo, "rev-parse", "HEAD")

	// Branch feat/demo with code + lockfile + binary file.
	runGit(t, repo, "checkout", "-b", "feat/demo")
	os.WriteFile(filepath.Join(repo, "app.go"), []byte("package app\nfunc Hello() string { return \"hi\" }\n"), 0o644)
	os.WriteFile(filepath.Join(repo, "go.sum"), []byte("example.com/mod v1.0.0 h1:abc\n"), 0o644)
	os.WriteFile(filepath.Join(repo, "blob.bin"), []byte{0x00, 0x01, 0x02, 0xff}, 0o644)
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "--no-verify", "-m", "add hello helper")
	head1 := runGit(t, repo, "rev-parse", "HEAD")

	runner := command.Exec{}
	pkt, err := BuildPacket(context.Background(), runner, PacketInput{
		RepoDir:  repo,
		BaseRef:  "main",
		Criteria: "Add Hello() function",
		PRBody:   "Adds Hello().",
	})
	if err != nil {
		t.Fatalf("BuildPacket: %v", err)
	}
	if pkt.BaseSHA != baseSHA || pkt.HeadSHA != head1 {
		t.Fatalf("unexpected SHAs: base=%s head=%s", pkt.BaseSHA, pkt.HeadSHA)
	}
	if len(pkt.BinaryFiles) != 1 || pkt.BinaryFiles[0] != "blob.bin" {
		t.Fatalf("expected blob.bin in BinaryFiles, got %v", pkt.BinaryFiles)
	}
	if len(pkt.ExcludedDiffFiles) != 1 || pkt.ExcludedDiffFiles[0] != "go.sum" {
		t.Fatalf("expected go.sum in ExcludedDiffFiles, got %v", pkt.ExcludedDiffFiles)
	}
	if strings.Contains(pkt.DiffText, "example.com/mod") {
		t.Fatal("expected go.sum diff body to be excluded")
	}
	if !strings.Contains(pkt.RenderedPrompt, "add hello helper") || !strings.Contains(pkt.RenderedPrompt, "blob.bin [BINARY]") {
		t.Fatal("expected commit log and binary marker in rendered prompt")
	}

	// Enforce MaxPacketBytes fail-closed.
	if _, err := BuildPacket(context.Background(), runner, PacketInput{
		RepoDir:        repo,
		BaseRef:        "main",
		Criteria:       "Add Hello() function",
		MaxPacketBytes: 100,
	}); err == nil {
		t.Fatal("expected MaxPacketBytes error")
	}

	// Advance main with an unrelated commit and cleanly rebase feat/demo -> range-diff unchanged!
	runGit(t, repo, "checkout", "main")
	os.WriteFile(filepath.Join(repo, "README.md"), []byte("# readme\n"), 0o644)
	runGit(t, repo, "add", "README.md")
	runGit(t, repo, "commit", "--no-verify", "-m", "docs")
	newBase := runGit(t, repo, "rev-parse", "HEAD")

	runGit(t, repo, "checkout", "feat/demo")
	runGit(t, repo, "rebase", "main")
	head2 := runGit(t, repo, "rev-parse", "HEAD")

	ok, err := VerifyRangeDiffUnchanged(context.Background(), runner, repo, baseSHA, head1, newBase, head2)
	if err != nil || !ok {
		t.Fatalf("expected clean rebase range-diff unchanged, got ok=%v err=%v", ok, err)
	}

	// Modify commit on feat/demo -> range-diff MUST refuse!
	os.WriteFile(filepath.Join(repo, "app.go"), []byte("package app\nfunc Hello() string { return \"changed\" }\n"), 0o644)
	runGit(t, repo, "add", "app.go")
	runGit(t, repo, "commit", "--no-verify", "--amend", "--no-edit")
	head3 := runGit(t, repo, "rev-parse", "HEAD")

	ok, err = VerifyRangeDiffUnchanged(context.Background(), runner, repo, baseSHA, head1, newBase, head3)
	if err != nil || ok {
		t.Fatalf("expected modified rebase range-diff to fail closed, got ok=%v err=%v", ok, err)
	}
}

func TestBuildPacketCriterionTwoDependsOnRepositoryVisibility(t *testing.T) {
	const (
		publicCriterion  = `2. Information leaks & internal contamination: Block if the diff, commit messages, binary additions, or PR body leak internal hostnames, internal IPs, internal URLs, unpublished business details, chat transcripts, approval history, "who decided what" attribution, or internal agent operational instructions.`
		privateCriterion = `2. Information leaks & internal contamination: This repository is private: internal hostnames, internal IPs and internal URLs are allowed. Block if the diff, commit messages, binary additions, or PR body leak unpublished business details, chat transcripts, approval history, "who decided what" attribution, internal agent operational instructions, secrets, or credentials.`
	)
	privateRules := []string{"git.example.com/team/private-dotfiles"}
	cases := []struct {
		name      string
		remoteURL string
		wantLine  string
	}{
		{name: "private remote", remoteURL: "https://git.example.com/team/private-dotfiles", wantLine: privateCriterion},
		{name: "public remote", remoteURL: "https://github.com/example/public-tool", wantLine: publicCriterion},
		{name: "unmatched remote", remoteURL: "https://code.example.net/team/tool", wantLine: publicCriterion},
		{name: "unreadable remote", wantLine: publicCriterion},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := newPacketTestRepo(t)
			if tc.remoteURL != "" {
				runGit(t, repo, "remote", "add", "origin", tc.remoteURL)
			}
			pkt, err := BuildPacket(context.Background(), command.Exec{}, PacketInput{
				RepoDir:          repo,
				BaseRef:          "main",
				Criteria:         "Review the change",
				PublicRepoRules:  []string{"github.com/example/public-tool"},
				PrivateRepoRules: privateRules,
			})
			if err != nil {
				t.Fatalf("BuildPacket: %v", err)
			}
			for _, line := range strings.Split(pkt.RenderedPrompt, "\n") {
				if strings.HasPrefix(line, "2. Information leaks & internal contamination:") {
					if line != tc.wantLine {
						t.Fatalf("criterion 2 = %q, want %q", line, tc.wantLine)
					}
					return
				}
			}
			t.Fatal("criterion 2 was not rendered")
		})
	}
}

func newPacketTestRepo(t *testing.T) string {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-b", "main")
	runGit(t, repo, "config", "user.name", "Test")
	runGit(t, repo, "config", "user.email", "test@example.invalid")
	runGit(t, repo, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "file.txt")
	runGit(t, repo, "commit", "-m", "initial")
	runGit(t, repo, "checkout", "-b", "feature")
	if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "file.txt")
	runGit(t, repo, "commit", "-m", "change file")
	return repo
}

func TestRunDriversWithFakeBinaries(t *testing.T) {
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	os.MkdirAll(repo, 0o755)
	settings := filepath.Join(tmp, "settings.json")
	os.WriteFile(settings, []byte(`{}`), 0o600)

	// Fake agy verifying HERDR_* stripped, stdin stream-json received, and .agents/hooks.json present.
	fakeAgy := filepath.Join(tmp, "fake-agy")
	script := `#!/bin/sh
if [ -n "$HERDR_PANE_ID" ]; then echo "HERDR_PANE_ID leaked" >&2; exit 2; fi
if [ ! -f ".agents/hooks.json" ]; then echo "missing hooks.json" >&2; exit 2; fi
BODY=$(cat)
case "$BODY" in *'"event":"user"'*) ;; *) echo "missing stream-json stdin" >&2; exit 2;; esac
printf '{"event":"result","result":{"status":"SUCCESS","structured_output":{"verdict":"ACCEPT","deletion_opportunity":"None","findings":[]}}}\n'
`
	os.WriteFile(fakeAgy, []byte(script), 0o755)

	res, err := Run(context.Background(), RunOptions{
		Backend:  "agy",
		RepoRoot: repo,
		SelfExe:  "/usr/local/bin/herdarchy",
		Prompt:   "review this",
		BaseEnv:  []string{"PATH=/usr/bin:/bin", "HERDR_PANE_ID=w1:p1", "HOME=" + tmp},
		Config: config.Review{
			TimeoutSeconds: 30,
			Agy: config.ReviewAgyConfig{
				Command:      fakeAgy,
				Model:        "test-model",
				SettingsFile: settings,
			},
		},
	})
	if err != nil {
		t.Fatalf("Run agy: %v", err)
	}
	if res.Response.Verdict != store.VerdictAccept {
		t.Fatalf("unexpected verdict: %+v", res)
	}

	// Fake agy returning 429 must classify as Transient and save a 0600 failure log.
	fakeAgy429 := filepath.Join(tmp, "fake-agy-429")
	os.WriteFile(fakeAgy429, []byte("#!/bin/sh\necho 'HTTP 429 rate limit exceeded' >&2\nexit 1\n"), 0o755)
	res429, err := Run(context.Background(), RunOptions{
		Backend:  "agy",
		RepoRoot: repo,
		SelfExe:  "/usr/local/bin/herdarchy",
		Prompt:   "review this",
		BaseEnv:  []string{"PATH=/usr/bin:/bin", "HOME=" + tmp},
		Config: config.Review{
			TimeoutSeconds: 30,
			Agy: config.ReviewAgyConfig{
				Command:      fakeAgy429,
				SettingsFile: settings,
			},
		},
	})
	if err == nil || !res429.Transient {
		t.Fatalf("expected transient error on 429, got res=%+v err=%v", res429, err)
	}
	if res429.RawLogPath != "" {
		defer os.Remove(res429.RawLogPath)
		fi, serr := os.Stat(res429.RawLogPath)
		if serr != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("expected 0600 failure log, got fi=%v err=%v", fi, serr)
		}
	}
}

func TestResolvePastMiseShim(t *testing.T) {
	tmp := t.TempDir()
	shimDir := filepath.Join(tmp, "mise", "shims")
	realDir := filepath.Join(tmp, "real")
	miseDir := filepath.Join(tmp, ".local", "bin")
	for _, d := range []string{shimDir, realDir, miseDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	shimBin := filepath.Join(shimDir, "agy")
	realBin := filepath.Join(realDir, "agy")
	miseBin := filepath.Join(miseDir, "mise")
	os.WriteFile(shimBin, []byte("#!/bin/sh\nexit 1\n"), 0o755)
	os.WriteFile(realBin, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	os.WriteFile(miseBin, []byte("#!/bin/sh\nif [ \"$1\" = which ] && [ \"$2\" = agy ]; then echo '"+realBin+"'; fi\n"), 0o755)

	env := []string{"HOME=" + tmp, "PATH=" + shimDir + ":/usr/bin:/bin"}
	got := resolvePastMiseShim(context.Background(), "agy", env)
	if got != realBin {
		t.Fatalf("resolvePastMiseShim = %q, want %q", got, realBin)
	}
	// Non-shim absolute path is returned unchanged.
	if got := resolvePastMiseShim(context.Background(), realBin, env); got != realBin {
		t.Fatalf("non-shim resolvePastMiseShim = %q, want %q", got, realBin)
	}
}
