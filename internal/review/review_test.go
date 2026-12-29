package review

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestCleanReviewEnvAlwaysMarksReviewSubprocess(t *testing.T) {
	for _, overrides := range []map[string]string{nil, {"HERDARCHY_REVIEW": ""}, {"HERDARCHY_REVIEW": "0"}} {
		env := cleanReviewEnv([]string{"HERDARCHY_REVIEW=0"}, overrides, nil)
		if got := lookupEnvSlice(env, "HERDARCHY_REVIEW"); got != "1" {
			t.Fatalf("review marker = %q, want 1", got)
		}
	}
	if env := cleanReviewEnv([]string{"REVIEW_SECRET=caller"}, nil, []string{"REVIEW_SECRET"}); lookupEnvSlice(env, "REVIEW_SECRET") != "" {
		t.Fatalf("unset variable leaked into review env: %v", env)
	}
}

func TestAgyReviewEnvKeepsTemporaryHomeAndXDG(t *testing.T) {
	fakeHome := filepath.Join(t.TempDir(), "invented-home")
	env := agyReviewEnv(
		[]string{"HOME=/caller/home", "XDG_CONFIG_HOME=/caller/config", "XDG_STATE_HOME=/caller/state"},
		config.ReviewAgyConfig{Env: map[string]string{"HOME": "/profile/home", "XDG_CONFIG_HOME": "/profile/config"}},
		fakeHome,
		[]string{"HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME"},
	)
	want := map[string]string{
		"HOME":            fakeHome,
		"XDG_CONFIG_HOME": filepath.Join(fakeHome, ".config"),
		"XDG_STATE_HOME":  filepath.Join(fakeHome, ".local", "state"),
	}
	for key, value := range want {
		if got := lookupEnvSlice(env, key); got != value {
			t.Errorf("%s=%q, want %q", key, got, value)
		}
	}
}

func TestLinkAgyHostAuthLinksOnlyRequiredPathsAndKeepsTargets(t *testing.T) {
	root := t.TempDir()
	hostHome := filepath.Join(root, "caller-home")
	fakeHome := filepath.Join(root, "temporary-home")
	session := filepath.Join(hostHome, ".gemini", "antigravity-unified-session")
	keychains := filepath.Join(hostHome, "Library", "Keychains")
	if err := os.MkdirAll(filepath.Dir(session), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(session, []byte("placeholder session"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(keychains, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := linkAgyHostAuth(fakeHome, hostHome, "darwin"); err != nil {
		t.Fatalf("linkAgyHostAuth: %v", err)
	}
	want := map[string]string{
		filepath.Join(fakeHome, ".gemini", "antigravity-unified-session"): session,
		filepath.Join(fakeHome, "Library", "Keychains"):                   keychains,
	}
	var links []string
	err := filepath.WalkDir(fakeHome, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			links = append(links, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != len(want) {
		t.Fatalf("symlink paths = %v, want exactly %d links", links, len(want))
	}
	for link, target := range want {
		got, err := os.Readlink(link)
		if err != nil || got != target {
			t.Errorf("Readlink(%q) = %q, %v; want %q", link, got, err, target)
		}
	}
	if err := os.RemoveAll(fakeHome); err != nil {
		t.Fatalf("remove temporary home: %v", err)
	}
	for _, target := range []string{session, keychains} {
		if _, err := os.Stat(target); err != nil {
			t.Errorf("temporary cleanup changed link target %q: %v", target, err)
		}
	}
}

func TestLinkAgyHostAuthFailures(t *testing.T) {
	t.Run("unsupported platform", func(t *testing.T) {
		err := linkAgyHostAuth(filepath.Join(t.TempDir(), "home"), "/invented/home", "linux")
		if err == nil || !strings.Contains(err.Error(), "only on macOS") {
			t.Fatalf("error = %v, want macOS-only reason", err)
		}
	})
	t.Run("missing session", func(t *testing.T) {
		home := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, "Library", "Keychains"), 0o700); err != nil {
			t.Fatal(err)
		}
		err := linkAgyHostAuth(filepath.Join(t.TempDir(), "temporary-home"), home, "darwin")
		if err == nil || !strings.Contains(err.Error(), ".gemini/antigravity-unified-session") {
			t.Fatalf("error = %v, want missing session path reason", err)
		}
	})
	t.Run("missing keychains", func(t *testing.T) {
		home := t.TempDir()
		session := filepath.Join(home, ".gemini", "antigravity-unified-session")
		if err := os.MkdirAll(filepath.Dir(session), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(session, []byte("placeholder"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := linkAgyHostAuth(filepath.Join(t.TempDir(), "temporary-home"), home, "darwin")
		if err == nil || !strings.Contains(err.Error(), "Library/Keychains") {
			t.Fatalf("error = %v, want missing keychains path reason", err)
		}
	})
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
	runGit(t, repo, "commit", "-m", "initial commit")
	baseSHA := runGit(t, repo, "rev-parse", "HEAD")

	// Branch feat/demo with code + lockfile + binary file.
	runGit(t, repo, "checkout", "-b", "feat/demo")
	os.WriteFile(filepath.Join(repo, "app.go"), []byte("package app\nfunc Hello() string { return \"hi\" }\n"), 0o644)
	os.WriteFile(filepath.Join(repo, "go.sum"), []byte("example.com/mod v1.0.0 h1:abc\n"), 0o644)
	os.WriteFile(filepath.Join(repo, "blob.bin"), []byte{0x00, 0x01, 0x02, 0xff}, 0o644)
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "add hello helper")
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
	runGit(t, repo, "commit", "-m", "docs")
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
	runGit(t, repo, "commit", "--amend", "--no-edit")
	head3 := runGit(t, repo, "rev-parse", "HEAD")

	ok, err = VerifyRangeDiffUnchanged(context.Background(), runner, repo, baseSHA, head1, newBase, head3)
	if err != nil || ok {
		t.Fatalf("expected modified rebase range-diff to fail closed, got ok=%v err=%v", ok, err)
	}
}

func initReviewPacketRepo(t *testing.T) string {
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
	runGit(t, repo, "config", "core.excludesFile", "/dev/null")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "--all")
	runGit(t, repo, "commit", "-m", "initial commit")
	runGit(t, repo, "checkout", "-b", "feat/generated")
	return repo
}

func writeReviewPacketFile(t *testing.T, repo, name string, data []byte) {
	t.Helper()
	file := filepath.Join(repo, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func commitReviewPacketFiles(t *testing.T, repo string) {
	t.Helper()
	runGit(t, repo, "add", "--all")
	runGit(t, repo, "commit", "-m", "add generated build output")
}

func TestBuildPacketUsesHeadLinguistGeneratedAttributes(t *testing.T) {
	repo := initReviewPacketRepo(t)
	writeReviewPacketFile(t, repo, ".gitattributes", []byte("*.bundle linguist-generated=true\n*.artifact linguist-generated\n*.unset -linguist-generated\n*.false linguist-generated=false\n"))
	writeReviewPacketFile(t, repo, "out/generated.bundle", []byte("generated true payload\n"))
	writeReviewPacketFile(t, repo, "out/generated.artifact", []byte("generated set payload\n"))
	writeReviewPacketFile(t, repo, "out/explicit.unset", []byte("explicit unset payload\n"))
	writeReviewPacketFile(t, repo, "out/explicit.false", []byte("explicit false payload\n"))
	commitReviewPacketFiles(t, repo)

	pkt, err := BuildPacket(context.Background(), command.Exec{}, PacketInput{
		RepoDir: repo, BaseRef: "main", Criteria: "Review the source change",
	})
	if err != nil {
		t.Fatalf("BuildPacket: %v", err)
	}
	changed := make(map[string]ChangedFile, len(pkt.ChangedFiles))
	for _, file := range pkt.ChangedFiles {
		changed[file.Path] = file
	}
	for _, name := range []string{"out/generated.bundle", "out/generated.artifact"} {
		file, ok := changed[name]
		if !ok || !file.DiffExcluded {
			t.Errorf("expected %s to remain listed and have its diff excluded, got %+v (present=%v)", name, file, ok)
		}
		if strings.Contains(pkt.DiffText, name) || strings.Contains(pkt.DiffText, strings.TrimPrefix(name, "out/")) {
			t.Errorf("expected generated diff for %s to be omitted", name)
		}
	}
	for _, name := range []string{"out/explicit.unset", "out/explicit.false"} {
		file, ok := changed[name]
		if !ok || file.DiffExcluded {
			t.Errorf("expected %s to remain included, got %+v (present=%v)", name, file, ok)
		}
		if !strings.Contains(pkt.DiffText, name) {
			t.Errorf("expected diff for %s to remain in packet", name)
		}
	}
}

func TestBuildPacketIgnoresUncommittedLinguistGeneratedAttributes(t *testing.T) {
	repo := initReviewPacketRepo(t)
	writeReviewPacketFile(t, repo, "out/app.mjs", []byte("working tree attribute must not hide this diff\n"))
	commitReviewPacketFiles(t, repo)
	writeReviewPacketFile(t, repo, ".gitattributes", []byte("out/app.mjs linguist-generated=true\n"))

	pkt, err := BuildPacket(context.Background(), command.Exec{}, PacketInput{
		RepoDir: repo, BaseRef: "main", Criteria: "Review the source change",
	})
	if err != nil {
		t.Fatalf("BuildPacket: %v", err)
	}
	if len(pkt.ChangedFiles) != 1 || pkt.ChangedFiles[0].Path != "out/app.mjs" || pkt.ChangedFiles[0].DiffExcluded {
		t.Fatalf("expected committed file to remain listed and included based on HEAD attributes, got %+v", pkt.ChangedFiles)
	}
	if !strings.Contains(pkt.DiffText, "working tree attribute must not hide this diff") {
		t.Fatal("expected generated-looking file diff to remain in packet")
	}
}

func TestBuildPacketGeneratedDiffFitsPacketSizeLimit(t *testing.T) {
	repo := initReviewPacketRepo(t)
	writeReviewPacketFile(t, repo, ".gitattributes", []byte("out/bundle.mjs linguist-generated=true\n"))
	writeReviewPacketFile(t, repo, "out/bundle.mjs", []byte(strings.Repeat("generated payload ", 10*1024)+"\n"))
	commitReviewPacketFiles(t, repo)

	pkt, err := BuildPacket(context.Background(), command.Exec{}, PacketInput{
		RepoDir: repo, BaseRef: "main", Criteria: "Review the source change",
	})
	if err != nil {
		t.Fatalf("BuildPacket should fit after generated hunks are omitted: %v", err)
	}
	if pkt.ByteSize > DefaultMaxPacketBytes {
		t.Fatalf("packet size %d exceeds limit %d", pkt.ByteSize, DefaultMaxPacketBytes)
	}
	var generatedListed bool
	for _, file := range pkt.ChangedFiles {
		if file.Path == "out/bundle.mjs" && file.DiffExcluded {
			generatedListed = true
		}
	}
	if !generatedListed {
		t.Fatalf("expected generated file listed as diff-excluded, got %+v", pkt.ChangedFiles)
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
			repo := newVisibilityPacketTestRepo(t)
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

func TestBuildPacketReviewPromptCriteriaOneFourAndSix(t *testing.T) {
	repo := initReviewPacketRepo(t)
	writeReviewPacketFile(t, repo, "sample.go", []byte("package sample\nconst label = \"synthetic\"\n"))
	commitReviewPacketFiles(t, repo)

	pkt, err := BuildPacket(context.Background(), command.Exec{}, PacketInput{
		RepoDir:  repo,
		BaseRef:  "main",
		Criteria: "Add a synthetic sample package.",
	})
	if err != nil {
		t.Fatalf("BuildPacket: %v", err)
	}
	if !strings.Contains(pkt.RenderedPrompt, "these 6 standing block criteria:") {
		t.Fatal("expected updated standing block criteria count")
	}

	criteria := make(map[string]string)
	for _, line := range strings.Split(pkt.RenderedPrompt, "\n") {
		for _, prefix := range []string{"1. Acceptance criteria & introduced defects:", "2. Information leaks & internal contamination:", "4. Unnecessary additions (\"deletion_opportunity\"):", "6. Unnecessary mechanisms:"} {
			if strings.HasPrefix(line, prefix) {
				criteria[prefix] = line
			}
		}
	}
	want := map[string]string{
		"1. Acceptance criteria & introduced defects:":         `1. Acceptance criteria & introduced defects: Block if any acceptance criterion is unmet or if the diff introduces a concrete bug, security flaw, race condition, or behavioral regression. Pre-existing issues, pure style preferences, and minor nits MUST be marked "advisory" (never "blocker"). Material copy-pasted duplication and unsubstantiated or redundant configuration bloat are Criterion 4 blockers; unnecessary mechanisms covered by Criterion 6 are blockers too, not style or nit exceptions.`,
		"2. Information leaks & internal contamination:":       `2. Information leaks & internal contamination: Block if the diff, commit messages, binary additions, or PR body leak internal hostnames, internal IPs, internal URLs, unpublished business details, chat transcripts, approval history, "who decided what" attribution, or internal agent operational instructions.`,
		"4. Unnecessary additions (\"deletion_opportunity\"):": `4. Unnecessary additions ("deletion_opportunity"): Identify in "deletion_opportunity" every part of the diff that could be deleted or simplified while still fully satisfying the acceptance criteria, including copy-pasted repetition of identical configuration blocks or logic across multiple places when a shared block or existing structure would express it more concisely; write "None" only if nothing can be safely removed. Mark unnecessary components, speculative abstractions, dead code, and material copy-paste duplication or bloat as "blocker". Scrutinize unsubstantiated or redundant configuration additions (for example, duplicate keys or unused/unverified configuration entries lacking evidence) as "blocker" candidates; do not waive them through as "ACCEPT" or "advisory" merely because the acceptance criteria mention adding configuration or because they resemble style nits. Do not mark a missing preemptive disclaimer or contrast with an unrelated subject as "blocker" when the statement is already scoped accurately; unnecessary disclaimers or irrelevant contrasts added by the diff may be noted in "deletion_opportunity".`,
		"6. Unnecessary mechanisms:":                           `6. Unnecessary mechanisms: Block if the diff adds a new mechanism, wrapper, script, or excess code when an existing repository command, configuration option, or documented procedure already satisfies the requirement.`,
	}
	for prefix, expected := range want {
		if got := criteria[prefix]; got != expected {
			t.Errorf("criterion %q = %q, want %q", prefix, got, expected)
		}
	}
}

func newVisibilityPacketTestRepo(t *testing.T) string {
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

	// Fake agy checks the fixed isolation arguments, stripped HERDR_* values,
	// profile environment removal, stream-json stdin, and hook guard.
	fakeAgy := filepath.Join(tmp, "fake-agy")
	script := `#!/bin/sh
if [ -n "$HERDR_PANE_ID" ]; then echo "HERDR_PANE_ID leaked" >&2; exit 2; fi
if [ -n "$REVIEW_SECRET" ]; then echo "REVIEW_SECRET leaked" >&2; exit 2; fi
if [ "$PROFILE_MODE" != "fixture" ]; then echo "PROFILE_MODE missing" >&2; exit 2; fi
case "$HOME" in */home) ;; *) echo "agy temporary HOME missing" >&2; exit 2;; esac
for required in --no-server --sandbox --disable-slash-commands herdarchy-reviewer; do
  printf '%s\n' "$@" | grep -Fxq -- "$required" || { echo "missing isolation argument: $required" >&2; exit 2; }
done
if [ ! -f ".agents/hooks.json" ]; then echo "missing hooks.json" >&2; exit 2; fi
grep -q 'hook-guard' .agents/hooks.json || { echo "missing hook guard" >&2; exit 2; }
BODY=$(cat)
case "$BODY" in *'"event":"user"'*) ;; *) echo "missing stream-json stdin" >&2; exit 2;; esac
printf '{"event":"result","result":{"status":"SUCCESS","structured_output":{"verdict":"ACCEPT","deletion_opportunity":"None","findings":[]}}}\n'
`
	os.WriteFile(fakeAgy, []byte(script), 0o755)
	fakePre := filepath.Join(tmp, "fake-pre")
	preScript := `#!/bin/sh
if [ -n "$REVIEW_SECRET" ]; then echo 'REVIEW_SECRET leaked to pre-command' >&2; exit 2; fi
if [ "$PROFILE_MODE" != "fixture" ]; then echo 'profile env missing from pre-command' >&2; exit 2; fi
`
	if err := os.WriteFile(fakePre, []byte(preScript), 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := Run(context.Background(), RunOptions{
		Backend:  "agy",
		RepoRoot: repo,
		SelfExe:  "/usr/local/bin/herdarchy",
		Prompt:   "review this",
		BaseEnv:  []string{"PATH=/usr/bin:/bin", "HERDR_PANE_ID=w1:p1", "HOME=" + tmp, "REVIEW_SECRET=caller"},
		UnsetEnv: []string{"REVIEW_SECRET"},
		Config: config.Review{
			TimeoutSeconds: 30,
			Agy: config.ReviewAgyConfig{
				Command:      fakeAgy,
				Model:        "test-model",
				SettingsFile: settings,
				PreCommand:   []string{fakePre},
				Env:          map[string]string{"PROFILE_MODE": "fixture"},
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
	if err == nil || !res429.Transient || !res429.UsageLimit {
		t.Fatalf("expected transient error on 429, got res=%+v err=%v", res429, err)
	}
	if res429.RawLogPath != "" {
		defer os.Remove(res429.RawLogPath)
		fi, serr := os.Stat(res429.RawLogPath)
		if serr != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("expected 0600 failure log, got fi=%v err=%v", fi, serr)
		}
	}

	pre429 := filepath.Join(tmp, "pre-429")
	if err := os.WriteFile(pre429, []byte("#!/bin/sh\necho 'API Error: Rate limit reached' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err = Run(context.Background(), RunOptions{
		Backend: "agy", RepoRoot: repo, Prompt: "review this", BaseEnv: []string{"PATH=/usr/bin:/bin", "HOME=" + tmp},
		Config: config.Review{TimeoutSeconds: 30, Agy: config.ReviewAgyConfig{Command: fakeAgy, PreCommand: []string{pre429}}},
	})
	if err == nil || !res.Transient || !res.UsageLimit {
		t.Fatalf("pre_command: expected transient usage-limit error, got res=%+v err=%v", res, err)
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

func TestRunCodexDriverKeepsReadOnlyFlags(t *testing.T) {
	tmp := t.TempDir()
	argsFile := filepath.Join(tmp, "args.txt")
	fakeCodex := filepath.Join(tmp, "fake-codex")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + argsFile + "'\nprintf '%s\\n' '{\"verdict\":\"ACCEPT\",\"deletion_opportunity\":\"None\",\"findings\":[]}'\n"
	if err := os.WriteFile(fakeCodex, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := Run(context.Background(), RunOptions{
		Backend: "codex", RepoRoot: tmp, Prompt: "review",
		BaseEnv: []string{"PATH=/usr/bin:/bin", "HOME=" + tmp},
		Config:  config.Review{TimeoutSeconds: 30, Codex: config.ReviewCodexConfig{Command: fakeCodex, Model: "fixture-model"}},
	})
	if err != nil || res.Response.Verdict != store.VerdictAccept {
		t.Fatalf("Run codex: result=%+v error=%v", res, err)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"exec\n", "--ephemeral\n", "--sandbox\nread-only\n", "--disable\nmulti_agent\n", "--output-schema\n", "-m\nfixture-model\n"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("missing read-only argument sequence %q in:\n%s", want, args)
		}
	}
}

func TestParseClaudeEnvelope(t *testing.T) {
	validJSON := `{"verdict":"ACCEPT","deletion_opportunity":"none","findings":[]}`
	resp, err := ParseClaudeEnvelope(`{"type":"result","subtype":"success","is_error":false,"result":"ok","structured_output":` + validJSON + `}`)
	if err != nil || resp.Verdict != store.VerdictAccept {
		t.Fatalf("structured_output: resp=%+v err=%v", resp, err)
	}

	resp, err = ParseClaudeEnvelope(`{"type":"result","subtype":"success","is_error":false,"result":"` + strings.ReplaceAll(validJSON, `"`, `\"`) + `","structured_output":null}`)
	if err != nil || resp.Verdict != store.VerdictAccept {
		t.Fatalf("result fallback: resp=%+v err=%v", resp, err)
	}

	for name, raw := range map[string]string{
		"empty":     "",
		"truncated": `<truncated>`,
		"is_error":  `{"type":"result","subtype":"success","is_error":true,"result":"boom"}`,
		"subtype":   `{"type":"result","subtype":"error_max_turns","is_error":false,"result":"stopped"}`,
		"bad_json":  `not json`,
	} {
		if _, err := ParseClaudeEnvelope(raw); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestRunClaudeDriverAndTransient429(t *testing.T) {
	tmp := t.TempDir()
	argsFile := filepath.Join(tmp, "args.txt")
	envFile := filepath.Join(tmp, "env.txt")
	stdinFile := filepath.Join(tmp, "stdin.txt")
	fakeClaude := filepath.Join(tmp, "fake-claude")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > '" + argsFile + "'\n" +
		"env > '" + envFile + "'\n" +
		"cat > '" + stdinFile + "'\n" +
		"printf '%s\\n' '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"structured_output\":{\"verdict\":\"ACCEPT\",\"deletion_opportunity\":\"none\",\"findings\":[]}}'\n"
	if err := os.WriteFile(fakeClaude, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := Run(context.Background(), RunOptions{
		Backend:  "claude",
		RepoRoot: tmp,
		Prompt:   "review prompt body",
		BaseEnv: []string{
			"PATH=/usr/bin:/bin",
			"HOME=" + tmp,
			"HERDR_PANE_ID=w1:p1",
			"CLAUDECODE=1",
			"CLAUDE_CODE_ENTRYPOINT=cli",
		},
		Config: config.Review{
			TimeoutSeconds: 30,
			Claude: config.ReviewClaudeConfig{
				Command: fakeClaude,
				Effort:  "high",
			},
		},
	})
	if err != nil {
		t.Fatalf("Run claude: %v", err)
	}
	if res.Backend != "claude" || res.Model != "opus" || res.Response.Verdict != store.VerdictAccept {
		t.Fatalf("unexpected result: %+v", res)
	}
	argsRaw, _ := os.ReadFile(argsFile)
	argsText := string(argsRaw)
	for _, want := range []string{"-p\n", "--no-session-persistence\n", "--output-format\njson\n", "--json-schema\n", "--tools\nRead,Glob,Grep\n", "--permission-mode\nplan\n", "--safe-mode\n", "--model\nopus\n", "--effort\nhigh\n"} {
		if !strings.Contains(argsText, want) {
			t.Errorf("missing flag %q in args:\n%s", want, argsText)
		}
	}
	envRaw, _ := os.ReadFile(envFile)
	for _, forbidden := range []string{"HERDR_PANE_ID=", "CLAUDECODE=", "CLAUDE_CODE_ENTRYPOINT="} {
		if strings.Contains(string(envRaw), forbidden) {
			t.Errorf("env leaked %q", forbidden)
		}
	}
	stdinRaw, _ := os.ReadFile(stdinFile)
	if string(stdinRaw) != "review prompt body" {
		t.Errorf("stdin = %q, want %q", string(stdinRaw), "review prompt body")
	}

	fakeClaude429 := filepath.Join(tmp, "fake-claude-429")
	os.WriteFile(fakeClaude429, []byte("#!/bin/sh\necho 'HTTP 429 rate limit exceeded' >&2\nexit 1\n"), 0o755)
	res429, err := Run(context.Background(), RunOptions{
		Backend:  "claude",
		RepoRoot: tmp,
		Prompt:   "review",
		BaseEnv:  []string{"PATH=/usr/bin:/bin", "HOME=" + tmp},
		Config: config.Review{
			TimeoutSeconds: 30,
			Claude:         config.ReviewClaudeConfig{Command: fakeClaude429, Model: "claude-opus-5-5"},
		},
	})
	if err == nil || !res429.Transient || !res429.UsageLimit || res429.Model != "claude-opus-5-5" {
		t.Fatalf("expected transient 429, got res=%+v err=%v", res429, err)
	}
	if res429.RawLogPath != "" {
		defer os.Remove(res429.RawLogPath)
		if fi, serr := os.Stat(res429.RawLogPath); serr != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("expected 0600 failure log, got fi=%v err=%v", fi, serr)
		}
	}
}

func TestClassifyTransientErrorBoundaries(t *testing.T) {
	const limit, auth, network = "HTTP 429 rate limit exceeded", "HTTP 401 unauthorized", "connection refused"
	const reject = `{"verdict":"REJECT","deletion_opportunity":"None","findings":[{"severity":"blocker","location":"a.go:2","impact":"rate limit","evidence":"429"}]}`
	claudeError := `{"type":"result","subtype":"error_during_execution","is_error":true,"result":%q}`
	for _, tc := range []struct {
		name, stderr, stdout  string
		transient, usageLimit bool
	}{
		{"agy error envelope", "", `{"event":"result","result":{"status":"ERROR","error":"RESOURCE_EXHAUSTED (code 429): limited"}}`, true, true},
		{"agy numeric code", "", "{\n\"error\": {\"code\": 429, \"status\": \"RESOURCE_EXHAUSTED\"}\n}", true, true},
		{"agy auth ignores prose", "", `{"status":"ERROR","error":"HTTP 401 unauthorized","response":"HTTP 429"}`, true, false},
		{"agy escaped reject", "", fmt.Sprintf(`{"status":"SUCCESS","response":%q}`, limit+"\n"+reject), false, false},
		{"agy prose without verdict", "", `{"status":"SUCCESS","response":"HTTP 429 is mishandled"}`, false, false},
		{"codex usage limit", "ERROR: You've hit your usage limit.", "", true, true},
		{"codex budget code", `{"error":{"type":"budget_exceeded","code":"429"}}`, "", true, true},
		{"codex truncated reject", limit, reject[:60], true, false},
		{"codex unquoted reject", "", "verdict: REJECT\n" + limit, false, false},
		{"codex auth after transcript", limit + "\nERROR: " + auth, "", true, false},
		{"codex network after transcript", limit + "\nERROR: " + network, "", true, false},
		{"claude generic envelope", limit, fmt.Sprintf(claudeError, "request failed"), true, true},
		{"claude JSON in result", "", fmt.Sprintf(claudeError, `{"type":"error","error":{"type":"rate_limit_error"}}`), true, true},
		{"claude bare code", "API Error: 429 {\"error\":{\"code\":429}}", "", true, true},
		{"claude status", "", `{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"result":"limited"}`, true, true},
		{"claude reject", "", fmt.Sprintf(`{"type":"result","subtype":"success","result":%q}`, reject), false, false},
		{"claude auth", "", fmt.Sprintf(claudeError, auth), true, false},
		{"claude network", network, fmt.Sprintf(claudeError, "request failed"), true, false},
	} {
		if transient, reason, usageLimit := ClassifyTransientError(tc.stderr, tc.stdout); transient != tc.transient || usageLimit != tc.usageLimit {
			t.Errorf("%s: transient=%v usageLimit=%v reason=%q", tc.name, transient, usageLimit, reason)
		}
	}
}
