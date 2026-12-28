package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/config"
)

// DriverResult is the outcome of running an independent reviewer backend.
type DriverResult struct {
	Response        Response
	Backend         string
	Model           string
	RawLogPath      string
	Transient       bool
	TransientReason string
	UsageLimit      bool
}

func (res *DriverResult) markTransient(classification TransientClassification) {
	res.Transient = true
	res.TransientReason = classification.Reason
	res.UsageLimit = classification.UsageLimit
}

// RunOptions configures one backend invocation.
type RunOptions struct {
	Backend  string
	Config   config.Review
	UnsetEnv []string
	RepoRoot string
	SelfExe  string
	Prompt   string
	BaseEnv  []string
}

// Run executes the selected reviewer backend (`agy`, `codex`, or `claude`) in
// a fresh, isolated, non-interactive session and validates its structured JSON
// response.
func Run(ctx context.Context, opts RunOptions) (DriverResult, error) {
	backend := strings.ToLower(strings.TrimSpace(opts.Backend))
	if backend == "" {
		backend = strings.ToLower(strings.TrimSpace(opts.Config.DefaultBackend))
	}
	if backend == "" {
		backend = "agy"
	}
	timeoutSec := opts.Config.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = 300
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	switch backend {
	case "agy":
		return runAgy(runCtx, opts, timeoutSec)
	case "codex":
		return runCodex(runCtx, opts)
	case "claude":
		return runClaude(runCtx, opts)
	default:
		return DriverResult{Backend: backend}, fmt.Errorf("unsupported review backend %q (want agy, codex, or claude)", backend)
	}
}

func runAgy(ctx context.Context, opts RunOptions, timeoutSec int) (DriverResult, error) {
	cfg := opts.Config.Agy
	bin := strings.TrimSpace(cfg.Command)
	if bin == "" {
		bin = "agy"
	}
	bin = resolvePastMiseShim(ctx, bin, opts.BaseEnv)
	res := DriverResult{Backend: "agy", Model: strings.TrimSpace(cfg.Model)}

	// Optional pre-command (e.g. gateway relay readiness check configured in private.toml).
	if len(cfg.PreCommand) > 0 {
		preEnv := cleanReviewEnv(opts.BaseEnv, cfg.Env, opts.UnsetEnv)
		preOut, preErr, err := execWithGroupTimeout(ctx, opts.RepoRoot, preEnv, nil, cfg.PreCommand[0], cfg.PreCommand[1:]...)
		if err != nil {
			res.RawLogPath = saveFailureLog("agy-precmd-", preOut, preErr)
			res.Transient = true
			res.TransientReason = fmt.Sprintf("review pre_command failed: %v", err)
			if classification, transient := ClassifyTransientError(preErr, preOut); transient && classification.UsageLimit {
				res.UsageLimit = true
				res.TransientReason = classification.Reason
			}
			return res, errors.New(res.TransientReason)
		}
	}

	settingsPath := expandHome(strings.TrimSpace(cfg.SettingsFile), opts.BaseEnv)
	if settingsPath != "" {
		fi, err := os.Stat(settingsPath)
		if err != nil || fi.IsDir() {
			return res, fmt.Errorf("agy settings_file is missing or unreadable: %s", settingsPath)
		}
	}

	selfExe := strings.TrimSpace(opts.SelfExe)
	if selfExe == "" {
		if exe, err := os.Executable(); err == nil {
			selfExe = exe
		}
	}
	if selfExe == "" {
		return res, errors.New("cannot resolve herdarchy executable path for agy PreToolUse guard")
	}

	tmpDir, err := os.MkdirTemp("", "herdarchy-review-agy-")
	if err != nil {
		return res, fmt.Errorf("create temp review dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		return res, err
	}

	agentRoot := filepath.Join(tmpDir, "agent")
	fakeHome := filepath.Join(tmpDir, "home")
	if err := os.MkdirAll(filepath.Join(agentRoot, ".agents", "agents"), 0o700); err != nil {
		return res, err
	}
	if err := os.MkdirAll(filepath.Join(fakeHome, ".config"), 0o700); err != nil {
		return res, err
	}
	if err := os.MkdirAll(filepath.Join(fakeHome, ".local", "state"), 0o700); err != nil {
		return res, err
	}
	if cfg.UseHostAuth {
		if err := linkAgyHostAuth(fakeHome, lookupEnvSlice(callerEnvironment(opts.BaseEnv), "HOME"), runtime.GOOS); err != nil {
			return res, err
		}
	}

	// Write isolated read-only reviewer agent definition and PreToolUse repo-boundary guard.
	agentDoc := "---\n" +
		"name: herdarchy-reviewer\n" +
		"description: Independent read-only code reviewer.\n" +
		"mainAgent: true\n" +
		"subagent: false\n" +
		"tools: [read_file]\n" +
		"commandExecutionPolicy: off\n" +
		"inheritMcp: false\n" +
		"inheritCustomizations: true\n" +
		"excludeDefaultComponents: true\n" +
		"---\n" +
		"You are an independent, read-only code reviewer. Follow the user prompt strictly and return only valid JSON matching the schema.\n"
	if err := os.WriteFile(filepath.Join(agentRoot, ".agents", "agents", "herdarchy-reviewer.md"), []byte(agentDoc), 0o600); err != nil {
		return res, err
	}

	guardCmd := fmt.Sprintf("%s review hook-guard --repo %s", shellQuote(selfExe), shellQuote(opts.RepoRoot))
	hooksDoc := map[string]any{
		"herdarchy-review-boundary": map[string]any{
			"PreToolUse": []map[string]any{
				{
					"matcher": "*",
					"hooks": []map[string]any{
						{
							"type":    "command",
							"command": guardCmd,
							"timeout": 5,
						},
					},
				},
			},
		},
	}
	hooksJSON, err := json.Marshal(hooksDoc)
	if err != nil {
		return res, err
	}
	if err := os.WriteFile(filepath.Join(agentRoot, ".agents", "hooks.json"), hooksJSON, 0o600); err != nil {
		return res, err
	}

	args := []string{
		"--no-server",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--sandbox",
		"--disable-slash-commands",
		"--json-schema", ResponseJSONSchema,
		"--print-timeout", fmt.Sprintf("%ds", timeoutSec),
		"--agent", "herdarchy-reviewer",
		"--add-dir", opts.RepoRoot,
	}
	if settingsPath != "" {
		args = append(args, "--settings", settingsPath)
	}
	if res.Model != "" {
		args = append(args, "--model", res.Model)
	}
	args = append(args, cfg.ExtraArgs...)

	// Pass the prompt over stdin as stream-json NDJSON to avoid Linux MAX_ARG_STRLEN (128 KiB)
	// E2BIG errors and keep diff/criteria out of process argv (`ps`).
	streamInput, err := json.Marshal(map[string]any{
		"event": "user",
		"message": map[string]string{
			"role":    "user",
			"content": opts.Prompt,
		},
	})
	if err != nil {
		return res, fmt.Errorf("marshal agy stream-json input: %w", err)
	}

	// Isolate HOME / XDG_* so zero user global rules, skills, or private instructions leak in.
	runEnv := agyReviewEnv(opts.BaseEnv, cfg, fakeHome, opts.UnsetEnv)

	stdout, stderr, runErr := execWithGroupTimeout(ctx, agentRoot, runEnv, strings.NewReader(string(streamInput)+"\n"), bin, args...)
	if runErr != nil {
		res.RawLogPath = saveFailureLog("agy-review-failure-", stdout, stderr)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			res.Transient = true
			res.TransientReason = "agy reviewer timed out"
			return res, errors.New(res.TransientReason)
		}
		if classification, transient := ClassifyTransientError(stderr, stdout); transient {
			res.markTransient(classification)
			return res, fmt.Errorf("agy review transient failure (%s): %w", classification.Reason, runErr)
		}
		return res, fmt.Errorf("agy review failed: %w", runErr)
	}

	resp, err := ParseAgyEnvelope(stdout)
	if err != nil {
		res.RawLogPath = saveFailureLog("agy-review-failure-", stdout, stderr)
		if classification, transient := ClassifyTransientError(stderr, stdout); transient {
			res.markTransient(classification)
			return res, fmt.Errorf("agy review transient failure (%s): %w", classification.Reason, err)
		}
		return res, err
	}
	res.Response = resp
	return res, nil
}

func linkAgyHostAuth(fakeHome, hostHome, goos string) error {
	if goos != "darwin" {
		return errors.New("agy host auth is supported only on macOS")
	}
	if hostHome == "" {
		return errors.New("agy host auth requires HOME in the caller environment")
	}
	paths := []struct{ rel, destination string }{
		{rel: filepath.Join(".gemini", "antigravity-unified-session"), destination: filepath.Join(fakeHome, ".gemini", "antigravity-unified-session")},
		{rel: filepath.Join("Library", "Keychains"), destination: filepath.Join(fakeHome, "Library", "Keychains")},
	}
	for _, path := range paths {
		if _, err := os.Stat(filepath.Join(hostHome, path.rel)); err != nil {
			return fmt.Errorf("agy host auth requires caller HOME path %q to exist and be accessible", path.rel)
		}
	}
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path.destination), 0o700); err != nil {
			return fmt.Errorf("create agy host auth link parent: %w", err)
		}
		if err := os.Symlink(filepath.Join(hostHome, path.rel), path.destination); err != nil {
			return fmt.Errorf("create agy host auth link for %q: %w", path.rel, err)
		}
	}
	return nil
}

func agyReviewEnv(base []string, cfg config.ReviewAgyConfig, fakeHome string, unset []string) []string {
	overrides := make(map[string]string, len(cfg.Env)+3)
	for k, v := range cfg.Env {
		overrides[k] = v
	}
	locked := map[string]string{
		"HOME":            fakeHome,
		"XDG_CONFIG_HOME": filepath.Join(fakeHome, ".config"),
		"XDG_STATE_HOME":  filepath.Join(fakeHome, ".local", "state"),
	}
	for k, v := range locked {
		overrides[k] = v
	}
	env := cleanReviewEnv(base, overrides, unset)
	// The isolation paths stay locked even for callers that construct RunOptions directly.
	for k, v := range locked {
		env = setEnvValue(env, k, v)
	}
	return env
}

func setEnvValue(env []string, key, value string) []string {
	updated := false
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if ok && k == key {
			if !updated {
				out = append(out, key+"="+value)
				updated = true
			}
			continue
		}
		out = append(out, kv)
	}
	if !updated {
		out = append(out, key+"="+value)
	}
	return out
}

func runCodex(ctx context.Context, opts RunOptions) (DriverResult, error) {
	cfg := opts.Config.Codex
	bin := strings.TrimSpace(cfg.Command)
	if bin == "" {
		bin = "codex"
	}
	res := DriverResult{Backend: "codex", Model: strings.TrimSpace(cfg.Model)}

	tmpDir, err := os.MkdirTemp("", "herdarchy-review-codex-")
	if err != nil {
		return res, fmt.Errorf("create temp codex schema dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	schemaPath := filepath.Join(tmpDir, "review-schema.json")
	if err := os.WriteFile(schemaPath, []byte(ResponseJSONSchema), 0o600); err != nil {
		return res, err
	}

	var args []string
	if prof := strings.TrimSpace(cfg.Profile); prof != "" {
		args = append(args, "--profile", prof)
	}
	args = append(args,
		"exec",
		"--ephemeral",
		"--sandbox", "read-only",
		"-C", opts.RepoRoot,
		"--disable", "multi_agent",
		"--output-schema", schemaPath,
	)
	if res.Model != "" {
		args = append(args, "-m", res.Model)
	}
	if eff := strings.TrimSpace(cfg.Effort); eff != "" {
		args = append(args, "-c", "model_reasoning_effort="+eff)
	}
	args = append(args, cfg.ExtraArgs...)
	args = append(args, "-")

	runEnv := cleanReviewEnv(opts.BaseEnv, cfg.Env, opts.UnsetEnv)
	stdout, stderr, runErr := execWithGroupTimeout(ctx, opts.RepoRoot, runEnv, strings.NewReader(opts.Prompt), bin, args...)
	if runErr != nil {
		res.RawLogPath = saveFailureLog("codex-review-failure-", stdout, stderr)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			res.Transient = true
			res.TransientReason = "codex reviewer timed out"
			return res, errors.New(res.TransientReason)
		}
		if classification, transient := ClassifyTransientError(stderr, stdout); transient {
			res.markTransient(classification)
			return res, fmt.Errorf("codex review transient failure (%s): %w", classification.Reason, runErr)
		}
		return res, fmt.Errorf("codex review failed: %w", runErr)
	}
	if ContainsTruncationMarker(stdout, stderr) {
		res.RawLogPath = saveFailureLog("codex-review-failure-", stdout, stderr)
		return res, errors.New("codex reviewer output contained a <truncated> marker")
	}
	resp, err := ParseAndValidateResponse(stdout)
	if err != nil {
		res.RawLogPath = saveFailureLog("codex-review-failure-", stdout, stderr)
		if classification, transient := ClassifyTransientError(stderr, stdout); transient {
			res.markTransient(classification)
			return res, fmt.Errorf("codex review transient failure (%s): %w", classification.Reason, err)
		}
		return res, err
	}
	res.Response = resp
	return res, nil
}

func runClaude(ctx context.Context, opts RunOptions) (DriverResult, error) {
	cfg := opts.Config.Claude
	bin := strings.TrimSpace(cfg.Command)
	if bin == "" {
		bin = "claude"
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = "opus"
	}
	res := DriverResult{Backend: "claude", Model: model}

	args := []string{
		"-p",
		"--no-session-persistence",
		"--output-format", "json",
		"--json-schema", ResponseJSONSchema,
		"--tools", "Read,Glob,Grep",
		"--permission-mode", "plan",
		"--safe-mode",
		"--model", res.Model,
	}
	if eff := strings.TrimSpace(cfg.Effort); eff != "" {
		args = append(args, "--effort", eff)
	}
	args = append(args, cfg.ExtraArgs...)

	base := opts.BaseEnv
	if base == nil {
		base = os.Environ()
	}
	filtered := make([]string, 0, len(base))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "CLAUDECODE" || k == "CLAUDE_CODE_ENTRYPOINT" {
			continue
		}
		filtered = append(filtered, kv)
	}
	runEnv := cleanReviewEnv(filtered, cfg.Env, opts.UnsetEnv)

	stdout, stderr, runErr := execWithGroupTimeout(ctx, opts.RepoRoot, runEnv, strings.NewReader(opts.Prompt), bin, args...)
	if runErr != nil {
		res.RawLogPath = saveFailureLog("claude-review-failure-", stdout, stderr)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			res.Transient = true
			res.TransientReason = "claude reviewer timed out"
			return res, errors.New(res.TransientReason)
		}
		if classification, transient := ClassifyTransientError(stderr, stdout); transient {
			res.markTransient(classification)
			return res, fmt.Errorf("claude review transient failure (%s): %w", classification.Reason, runErr)
		}
		return res, fmt.Errorf("claude review failed: %w", runErr)
	}
	if ContainsTruncationMarker(stdout, stderr) {
		res.RawLogPath = saveFailureLog("claude-review-failure-", stdout, stderr)
		return res, errors.New("claude reviewer output contained a <truncated> marker")
	}
	resp, err := ParseClaudeEnvelope(stdout)
	if err != nil {
		res.RawLogPath = saveFailureLog("claude-review-failure-", stdout, stderr)
		if classification, transient := ClassifyTransientError(stderr, stdout); transient {
			res.markTransient(classification)
			return res, fmt.Errorf("claude review transient failure (%s): %w", classification.Reason, err)
		}
		return res, err
	}
	res.Response = resp
	return res, nil
}

func execWithGroupTimeout(ctx context.Context, dir string, env []string, stdin *strings.Reader, name string, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	if stdin != nil {
		cmd.Stdin = stdin
	} else {
		cmd.Stdin = nil
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 500 * time.Millisecond
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func cleanReviewEnv(base []string, overrides map[string]string, unset []string) []string {
	base = callerEnvironment(base)
	m := make(map[string]string, len(base)+len(overrides))
	for _, kv := range base {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if strings.HasPrefix(k, "HERDR_") {
			continue
		}
		m[k] = v
	}
	for k, v := range overrides {
		m[k] = v
	}
	m["HERDARCHY_REVIEW"] = "1"
	for _, k := range unset {
		delete(m, k)
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}

func callerEnvironment(base []string) []string {
	if base == nil {
		return os.Environ()
	}
	return base
}

func lookupEnvSlice(env []string, key string) string {
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			return v
		}
	}
	return ""
}

// resolvePastMiseShim unwraps a mise shim (e.g. ~/.local/share/mise/shims/agy)
// using the caller's real environment before runAgy isolates HOME to a temp dir,
// where mise shims cannot locate ~/.config/mise or installed tool directories.
func resolvePastMiseShim(ctx context.Context, bin string, baseEnv []string) string {
	resolved := bin
	if !strings.ContainsRune(bin, filepath.Separator) {
		lp, err := lookPathInEnv(bin, baseEnv)
		if err != nil {
			return bin
		}
		resolved = lp
	}
	shimDir := filepath.Dir(resolved)
	if filepath.Base(shimDir) != "shims" || filepath.Base(filepath.Dir(shimDir)) != "mise" {
		return bin
	}
	miseBin := ""
	if home := lookupEnvSlice(baseEnv, "HOME"); home != "" {
		cand := filepath.Join(home, ".local", "bin", "mise")
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			miseBin = cand
		}
	}
	if miseBin == "" {
		if lp, err := lookPathInEnv("mise", baseEnv); err == nil {
			miseBin = lp
		}
	}
	if miseBin == "" {
		return bin
	}
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, _, err := execWithGroupTimeout(rctx, "", baseEnv, nil, miseBin, "which", filepath.Base(resolved))
	if err != nil {
		return bin
	}
	realPath := strings.TrimSpace(string(out))
	if realPath == "" {
		return bin
	}
	if fi, err := os.Stat(realPath); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
		return realPath
	}
	return bin
}

func lookPathInEnv(name string, env []string) (string, error) {
	pathVal := lookupEnvSlice(env, "PATH")
	if pathVal == "" {
		return exec.LookPath(name)
	}
	for _, dir := range filepath.SplitList(pathVal) {
		if dir == "" {
			dir = "."
		}
		cand := filepath.Join(dir, name)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return cand, nil
		}
	}
	return "", fmt.Errorf("%s not found in PATH", name)
}

func expandHome(p string, baseEnv []string) string {
	if p == "" || (p != "~" && !strings.HasPrefix(p, "~/")) {
		return p
	}
	home := ""
	for _, kv := range baseEnv {
		if k, v, ok := strings.Cut(kv, "="); ok && k == "HOME" {
			home = v
			break
		}
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home == "" {
		return p
	}
	if p == "~" {
		return home
	}
	return filepath.Join(home, p[2:])
}

func saveFailureLog(prefix, stdout, stderr string) string {
	f, err := os.CreateTemp("", prefix+"*.json")
	if err != nil {
		return ""
	}
	name := f.Name()
	_ = f.Chmod(0o600)
	payload, _ := json.Marshal(map[string]string{
		"stdout": stdout,
		"stderr": stderr,
	})
	_, _ = f.Write(payload)
	_ = f.Close()
	return name
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
