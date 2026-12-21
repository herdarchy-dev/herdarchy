package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/review"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestGateAgyMergeUsesToolArgumentCwd(t *testing.T) {
	t.Parallel()
	const command = "gh pr merge 7 --squash --match-head-commit " + parseGateHead
	tests := []struct {
		name  string
		shape string
		want  string
	}{
		{name: "camelCase toolInput Cwd", shape: "toolInput", want: "/repo/camel"},
		{name: "snake_case tool_input Cwd", shape: "tool_input", want: "/repo/snake"},
		{name: "toolCall args Cwd", shape: "toolCall", want: "/repo/args"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload := agyCwdPayload(t, tt.shape, command, tt.want)
			assertAgyMergeHeadDir(t, payload, tt.want)
		})
	}
}

func TestGateAgyMergeLeadingCdUsesLiteralDirectory(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cd   string
		want string
	}{
		{name: "absolute literal", cd: "/repo", want: "/repo"},
		{name: "relative literal", cd: "repo", want: "/workspace/top-level/repo"},
		{name: "single-quoted relative literal", cd: "'repo'", want: "/workspace/top-level/repo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			command := "cd " + tt.cd + " && gh pr merge 7 --squash --match-head-commit " + parseGateHead
			payload := agyCwdPayload(t, "toolCall", command, "")
			assertAgyMergeHeadDir(t, payload, tt.want)
		})
	}
	t.Run("multi-step leading cd", func(t *testing.T) {
		command := "cd /repo && git status && gh pr merge 7 --squash --match-head-commit " + parseGateHead
		payload := agyCwdPayload(t, "toolCall", command, "")
		assertAgyMergeHeadDir(t, payload, "/repo")
	})
}

func TestGateAgyPRCreateLeadingCdUsesEffectiveDirectory(t *testing.T) {
	t.Parallel()
	const payloadCwd = "/workspace/top-level"
	const targetDir = "/repo"
	bodyPath := filepath.Join(t.TempDir(), "pr-body.md")
	bodyText := "Add gate check for hierarchy mode.\n"
	if err := os.WriteFile(bodyPath, []byte(bodyText), 0o600); err != nil {
		t.Fatal(err)
	}

	newCreateHarness := func(t *testing.T) (*harness, *[]string) {
		t.Helper()
		h := newHarness(t)
		h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
		h.config(soloConfig + "\n[review]\npublic_repo_rules = [\"github.com/acme/*\"]\n")
		h.init("solo")
		if err := store.Write(context.Background(), filepath.Join(h.stateHome, "herdarchy"), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
			_, err := tx.RecordReview(store.ReviewRecord{
				GitCommonDir: filepath.Join(targetDir, ".git"),
				HeadSHA:      parseGateHead,
				Backend:      "agy",
				Verdict:      store.VerdictAccept,
				PRBodyHash:   review.HashText(bodyText),
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var dirs []string
		h.runner.Handle = func(name string, args []string) ([]byte, error) {
			if name != "git" {
				return nil, errors.New("unexpected command: " + name)
			}
			dir := ""
			if len(args) >= 2 && args[0] == "-C" {
				dir = args[1]
			}
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "remote get-url origin"):
				dirs = append(dirs, dir)
				return []byte("https://github.com/acme/widgets.git\n"), nil
			case strings.HasSuffix(joined, "rev-parse HEAD"):
				if dir != targetDir {
					return nil, errors.New("not a git repository: " + dir)
				}
				return []byte(parseGateHead + "\n"), nil
			case strings.Contains(joined, "--git-common-dir"):
				if dir != targetDir {
					return nil, errors.New("not a git repository: " + dir)
				}
				return []byte(filepath.Join(targetDir, ".git") + "\n"), nil
			default:
				return nil, errors.New("unexpected git command: " + joined)
			}
		}
		return h, &dirs
	}

	for _, tc := range []struct {
		name    string
		cmd     string
		wantDir string
		wantOK  bool
	}{
		{
			name:    "single leading cd",
			cmd:     "cd " + targetDir + " && gh pr create --body-file " + bodyPath,
			wantDir: targetDir,
			wantOK:  true,
		},
		{
			name:    "multi-step leading cd",
			cmd:     "cd " + targetDir + " && git push && gh pr create --body-file " + bodyPath,
			wantDir: targetDir,
			wantOK:  true,
		},
		{
			name:    "multiple cd keeps payload cwd",
			cmd:     "cd " + targetDir + " && cd /other && gh pr create --body-file " + bodyPath,
			wantDir: payloadCwd,
			wantOK:  false,
		},
		{
			name:    "cd after command keeps payload cwd",
			cmd:     "echo hi && cd " + targetDir + " && gh pr create --body-file " + bodyPath,
			wantDir: payloadCwd,
			wantOK:  false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, dirs := newCreateHarness(t)
			h.stdin = agyCwdPayload(t, "toolCall", tc.cmd, "")
			if code := h.run("gate", "bash", "--host", hostAgy); code != ExitOK {
				t.Fatalf("agy gate exit=%d stdout=%q stderr=%q", code, h.stdout.String(), h.stderr.String())
			}
			var resp map[string]string
			if err := json.Unmarshal(h.stdout.Bytes(), &resp); err != nil {
				t.Fatalf("decode agy response: %v (%q)", err, h.stdout.String())
			}
			wantDecision := "deny"
			if tc.wantOK {
				wantDecision = "allow"
			}
			if resp["decision"] != wantDecision {
				t.Fatalf("decision=%q, want %q (resp=%+v)", resp["decision"], wantDecision, resp)
			}
			if len(*dirs) == 0 || (*dirs)[0] != filepath.Clean(tc.wantDir) {
				t.Fatalf("origin lookup dirs=%v, want %q", *dirs, filepath.Clean(tc.wantDir))
			}
		})
	}
}

func TestGateAgyMergeRefusedCdFormsKeepPayloadCwd(t *testing.T) {
	t.Parallel()
	const payloadCwd = "/workspace/top-level"
	merge := "gh pr merge 7 --squash --match-head-commit " + parseGateHead
	tests := []struct {
		name string
		cmd  string
	}{
		{name: "semicolon", cmd: "cd /repo ; " + merge},
		{name: "cd flags", cmd: "cd -P && " + merge},
		{name: "multiple cd commands", cmd: "cd /repo && cd /elsewhere && " + merge},
		{name: "cd later in list", cmd: "echo ready && cd /repo && " + merge},
		{name: "expanded word", cmd: `cd "$X" && ` + merge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload := agyCwdPayload(t, "toolCall", tt.cmd, "")
			assertAgyMergeHeadDir(t, payload, payloadCwd)
		})
	}
}

func agyCwdPayload(t *testing.T, shape, command, argCwd string) string {
	t.Helper()
	payload := map[string]any{
		"cwd":           "/workspace/top-level",
		"workspacePath": "/workspace/workspace",
	}
	arg := map[string]any{"CommandLine": command}
	if argCwd != "" {
		arg["Cwd"] = argCwd
	}
	switch shape {
	case "toolInput":
		payload["toolInput"] = arg
	case "tool_input":
		payload["tool_input"] = arg
	case "toolCall":
		payload["toolCall"] = map[string]any{"name": "run_command", "args": arg}
	default:
		t.Fatalf("unknown payload shape %q", shape)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func assertAgyMergeHeadDir(t *testing.T, payload, wantDir string) {
	t.Helper()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	var headDirs []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "git" {
			return nil, errors.New("unexpected command: " + name)
		}
		joined := strings.Join(args, " ")
		if strings.HasSuffix(joined, "rev-parse HEAD") {
			if len(args) >= 4 && args[0] == "-C" {
				headDirs = append(headDirs, args[1])
			} else {
				headDirs = append(headDirs, "")
			}
			return []byte(parseGateHead + "\n"), nil
		}
		if strings.Contains(joined, "--git-common-dir") {
			return nil, errors.New("common directory unavailable")
		}
		return nil, errors.New("unexpected git command: " + joined)
	}
	h.stdin = payload
	if code := h.run("gate", "bash", "--host", hostAgy); code != ExitOK {
		t.Fatalf("agy gate exit=%d stdout=%q stderr=%q", code, h.stdout.String(), h.stderr.String())
	}
	if len(headDirs) != 1 {
		t.Fatalf("HEAD lookup dirs = %v, want one lookup", headDirs)
	}
	if headDirs[0] != filepath.Clean(wantDir) {
		t.Fatalf("HEAD lookup dir = %q, want %q", headDirs[0], filepath.Clean(wantDir))
	}
}
