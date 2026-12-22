package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command/commandtest"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
)

func TestPatrolStaleProcessConfig(t *testing.T) {
	t.Parallel()
	home := realTempDir(t)
	writeAt := func(rel string, mt time.Time) string {
		t.Helper()
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil || os.Chtimes(p, mt, mt) != nil {
			t.Fatalf("write/chtimes %s failed", p)
		}
		return p
	}
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	binPath := writeAt("bin/herdarchy", base.Add(-time.Hour))
	writeAt(".agents/skills/herdarchy/SKILL.md", base.Add(-time.Hour))
	writeAt(".codex/hooks.json", base.Add(10*time.Minute))
	writeAt(".claude/settings.json", base.Add(-time.Hour))
	writeAt(".gemini/config/hooks.json", base.Add(-time.Hour))

	runner := &commandtest.Fake{Handle: func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 3 && args[0] == "pane" && args[1] == "process-info" {
			pid := map[string]int{"p1": 101, "p2": 102, "p3": 103, "p4": 104}[args[len(args)-1]]
			return json.Marshal(map[string]any{"result": map[string]any{"process_info": map[string]any{
				"foreground_processes": []map[string]any{{"pid": pid, "name": "agent", "argv": []string{"codex"}}},
			}}})
		}
		if name == "env" {
			fmtStart := func(d time.Duration) string { return base.Add(d).Format("Mon Jan _2 15:04:05 2006") }
			return []byte("101 " + fmtStart(0) + "\n102 " + fmtStart(20*time.Minute) + "\n103 " + fmtStart(0) + "\n104 " + fmtStart(0) + "\n"), nil
		}
		return nil, errors.New("unexpected command: " + name)
	}}
	env := Env{Runner: runner, Getenv: func(k string) string {
		if k == "HOME" {
			return home
		}
		return ""
	}}
	agents := []herdr.Agent{
		{Name: "codex-old", Agent: "codex", PaneID: "p1"},
		{Name: "codex-new", Agent: "codex", PaneID: "p2"},
		{Name: "claude-ok", Agent: "claude", PaneID: "p3"},
		{Name: "agy-ok", Agent: "agy", PaneID: "p4"},
	}
	issues := staleProcessConfigIssues(context.Background(), env, herdr.Client{Runner: runner}, "local", agents, binPath)
	if len(issues) != 1 || issues[0].Kind != "stale_process_config" || issues[0].Subject != "codex-old" || !strings.Contains(issues[0].Detail, "~/.codex/hooks.json") || !strings.Contains(issues[0].Detail, "does not auto-restart") {
		t.Fatalf("unexpected stale issues: %+v", issues)
	}
	runner.Handle = func(name string, _ []string) ([]byte, error) {
		if name == "herdr" {
			return []byte(`{"result":{"process_info":{"foreground_processes":[{"pid":101,"name":"codex","argv":["codex"]}]}}}`), nil
		}
		return nil, errors.New("ps unavailable")
	}
	if got := staleProcessConfigIssues(context.Background(), env, herdr.Client{Runner: runner}, "local", agents[:1], binPath); len(got) != 0 {
		t.Fatalf("ps failure must return no issues, got %+v", got)
	}
}

func TestPatrolBinaryDrift(t *testing.T) {
	t.Parallel()
	home := realTempDir(t)
	cloneDir, revFile := filepath.Join(home, "clone"), filepath.Join(home, "herdarchy-rev")
	if err := os.MkdirAll(filepath.Join(cloneDir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(revFile, []byte("aaaaaaa1111111\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cloneRev := "aaaaaaa1111111"
	env := Env{
		Runner: &commandtest.Fake{Handle: func(name string, args []string) ([]byte, error) {
			if name == "git" && len(args) >= 4 && args[2] == "rev-parse" {
				return []byte(cloneRev + "\n"), nil
			}
			return nil, errors.New("unexpected command: " + name)
		}},
		Getenv: func(k string) string {
			if k == "HOME" {
				return home
			}
			return ""
		},
	}
	if got := binaryDriftIssues(context.Background(), env, "local", "", []string{cloneDir}, []string{revFile}); len(got) != 0 {
		t.Fatalf("empty binRev should produce no drift: %+v", got)
	}
	if got := binaryDriftIssues(context.Background(), env, "local", "aaaaaaa1111111", []string{cloneDir}, []string{revFile}); len(got) != 0 {
		t.Fatalf("matching revs should produce no drift: %+v", got)
	}
	cloneRev = "bbbbbbb2222222"
	if got := binaryDriftIssues(context.Background(), env, "local", "aaaaaaa1111111", []string{cloneDir}, []string{revFile}); len(got) != 1 || got[0].Kind != "binary_drift" || !strings.Contains(got[0].Detail, "bbbbbbb22222") {
		t.Fatalf("clone mismatch drift wrong: %+v", got)
	}
	cloneRev = "aaaaaaa1111111"
	if err := os.WriteFile(revFile, []byte("ccccccc3333333\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := binaryDriftIssues(context.Background(), env, "local", "aaaaaaa1111111", []string{cloneDir}, []string{revFile}); len(got) != 1 || got[0].Kind != "binary_drift" || !strings.Contains(got[0].Detail, "ccccccc33333") {
		t.Fatalf("rev_file mismatch drift wrong: %+v", got)
	}
}
