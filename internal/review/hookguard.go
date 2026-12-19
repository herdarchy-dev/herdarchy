package review

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

type agyPreToolUsePayload struct {
	ToolCall struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"toolCall"`
}

// EvaluateHookGuard enforces the read-only repository boundary for the `agy`
// PreToolUse hook. Only `read_file` targeting an existing absolute canonical
// path inside repoRoot (and outside any `.git` directory, case-insensitively)
// is allowed; everything else fails closed.
func EvaluateHookGuard(repoRoot string, rawStdin []byte) (bool, string) {
	resolvedRoot, err := filepath.EvalSymlinks(strings.TrimSpace(repoRoot))
	if err != nil {
		return false, fmt.Sprintf("unresolvable repository root: %v", err)
	}
	resolvedRoot, err = filepath.Abs(resolvedRoot)
	if err != nil {
		return false, fmt.Sprintf("invalid repository root: %v", err)
	}

	var payload agyPreToolUsePayload
	if err := json.Unmarshal(rawStdin, &payload); err != nil {
		return false, fmt.Sprintf("malformed PreToolUse payload: %v", err)
	}
	toolName := strings.TrimSpace(payload.ToolCall.Name)
	if toolName != "read_file" {
		return false, fmt.Sprintf("tool %q is not permitted in read-only review", toolName)
	}

	rawPath := ""
	for _, key := range []string{"Path", "path", "AbsolutePath", "file_path"} {
		if v, ok := payload.ToolCall.Args[key].(string); ok && strings.TrimSpace(v) != "" {
			rawPath = strings.TrimSpace(v)
			break
		}
	}
	if rawPath == "" {
		return false, "read_file call omitted target Path"
	}
	if !filepath.IsAbs(rawPath) {
		return false, fmt.Sprintf("read_file requires an absolute path inside repository root (got %q)", rawPath)
	}
	resolvedTarget, err := filepath.EvalSymlinks(rawPath)
	if err != nil {
		return false, fmt.Sprintf("cannot resolve path %q: %v", rawPath, err)
	}
	resolvedTarget, err = filepath.Abs(resolvedTarget)
	if err != nil {
		return false, fmt.Sprintf("cannot normalize path %q: %v", rawPath, err)
	}

	rel, err := filepath.Rel(resolvedRoot, resolvedTarget)
	if err != nil {
		return false, fmt.Sprintf("path %q is outside repository root", rawPath)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false, fmt.Sprintf("path %q resolves outside repository root", rawPath)
	}
	// Block `.git` case-insensitively on every path segment (protects macOS APFS `.GIT/config` too).
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if strings.EqualFold(seg, ".git") {
			return false, fmt.Sprintf("reading .git internals (%q) is blocked in review", rawPath)
		}
	}
	return true, ""
}
