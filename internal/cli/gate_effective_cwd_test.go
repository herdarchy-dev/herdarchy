package cli

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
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
