// Package config loads herdarchy settings from the config directory.
//
// Settings come from herdarchy.toml, then private.toml in the same directory.
// A key set in private.toml replaces the same key from herdarchy.toml.
// Either file may be missing. Deployment, brief, review and spawn settings
// are accepted only in private.toml.
package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/herdarchy-dev/herdarchy/internal/policy"
	"github.com/herdarchy-dev/herdarchy/internal/safefs"
)

// File names read from the config directory, in override order.
const (
	PublicFile  = "herdarchy.toml"
	PrivateFile = "private.toml"
)

// Config holds every setting.
type Config struct {
	Patrol  Patrol  `toml:"patrol"`
	Mail    Mail    `toml:"mail"`
	Worker  Worker  `toml:"worker"`
	Lint    Lint    `toml:"lint"`
	Gate    Gate    `toml:"gate"`
	Review  Review  `toml:"review"`
	Handoff Handoff `toml:"handoff"`
	Remote  Remote  `toml:"remote"`
	// Naming and Hierarchy feed internal/policy.
	Naming    Naming      `toml:"naming"`
	Hierarchy Hierarchy   `toml:"hierarchy"`
	Spawn     SpawnConfig `toml:"spawn"`
	Briefs    Briefs      `toml:"briefs"`

	// Deployment and Targets describe this host's enrollment.
	Deployment *Deployment       `toml:"deployment"`
	Targets    map[string]Target `toml:"targets"`
}

// Briefs configures private file paths for session-start role briefs.
type Briefs struct {
	MetaFile string `toml:"meta_file"`
	LeadFile string `toml:"lead_file"`
}

// Gate configures pre-action checks that depend on local command wrappers.
type Gate struct {
	ChezmoiSources map[string]string `toml:"chezmoi_sources"`
	AutoMerge      AutoMergeGate     `toml:"auto_merge"`
}

// AutoMergeGate opts repositories into the guarded pull request merge path.
type AutoMergeGate struct {
	Repos                      []string `toml:"repos"`
	DenyPaths                  []string `toml:"deny_paths"`
	MaxChangedLines            int      `toml:"max_changed_lines"`
	RequireLiveEvidenceForCode *bool    `toml:"require_live_evidence_for_code"`
}

func (g AutoMergeGate) validate() error {
	if g.MaxChangedLines < 0 {
		return fmt.Errorf("gate.auto_merge.max_changed_lines must be >= 0, got %d", g.MaxChangedLines)
	}
	for _, repo := range g.Repos {
		if !validOwnerRepo(repo) {
			return fmt.Errorf("gate.auto_merge.repos: expected OWNER/REPO, got %q", repo)
		}
	}
	for _, pattern := range g.DenyPaths {
		if err := validateAutoMergePattern(pattern); err != nil {
			return fmt.Errorf("gate.auto_merge.deny_paths: %q: %w", pattern, err)
		}
	}
	return nil
}

func validOwnerRepo(repo string) bool {
	if !ownerRepoPattern.MatchString(repo) {
		return false
	}
	for _, part := range strings.Split(repo, "/") {
		if strings.Trim(part, ".-") == "" {
			return false
		}
	}
	return true
}

var ownerRepoPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)

func validateAutoMergePattern(pattern string) error {
	if pattern == "" || pattern == ".." || strings.HasPrefix(pattern, "../") || strings.TrimSpace(pattern) != pattern || strings.ContainsRune(pattern, '\\') || hasControl(pattern) ||
		path.IsAbs(pattern) || path.Clean(pattern) != pattern {
		return errors.New("expected a clean repo-relative slash path glob")
	}
	for _, segment := range strings.Split(pattern, "/") {
		if _, err := path.Match(segment, ""); err != nil {
			return fmt.Errorf("invalid glob: %w", err)
		}
	}
	return nil
}

// DeniesPath matches a clean repo-relative path; ** matches whole zero or more segments.
func (g AutoMergeGate) DeniesPath(name string) (bool, error) {
	if name == "" || name == ".." || strings.HasPrefix(name, "../") || strings.ContainsRune(name, '\\') || hasControl(name) || path.IsAbs(name) || path.Clean(name) != name {
		return false, errors.New("changed path is not a clean repo-relative slash path")
	}
	for _, pattern := range g.DenyPaths {
		matched, err := matchAutoMergePath(pattern, name)
		if err != nil {
			return false, err
		}
		if matched {
			return true, nil
		}
	}
	return false, nil
}

func matchAutoMergePath(pattern, name string) (bool, error) {
	p, n := strings.Split(pattern, "/"), strings.Split(name, "/")
	prev := make([]bool, len(n)+1)
	prev[0] = true
	for _, segment := range p {
		next := make([]bool, len(n)+1)
		if segment == "**" {
			next[0] = prev[0]
			for j := 1; j <= len(n); j++ {
				next[j] = prev[j] || next[j-1]
			}
		} else {
			for j := 1; j <= len(n); j++ {
				matched, err := path.Match(segment, n[j-1])
				if err != nil {
					return false, err
				}
				next[j] = prev[j-1] && matched
			}
		}
		prev = next
	}
	return prev[len(n)], nil
}

// Review configures `herdarchy review` and `herdarchy gate pre-push`.
// Environment-specific values (models, gateway URLs, settings paths, repo
// visibility rules) live strictly in private.toml.
type Review struct {
	DefaultBackend         string                   `toml:"default_backend"`
	RequireDifferentFamily bool                     `toml:"require_different_family"`
	ProfileOrder           []string                 `toml:"profile_order"`
	TimeoutSeconds         int                      `toml:"timeout_seconds"`
	MaxPacketBytes         int                      `toml:"max_packet_bytes"`
	Gitleaks               *bool                    `toml:"gitleaks"`
	PublicRepoRules        []string                 `toml:"public_repo_rules"`
	PrivateRepoRules       []string                 `toml:"private_repo_rules"`
	Agy                    ReviewAgyConfig          `toml:"agy"`
	Codex                  ReviewCodexConfig        `toml:"codex"`
	Claude                 ReviewClaudeConfig       `toml:"claude"`
	Profiles               map[string]ReviewProfile `toml:"profiles"`
}

// ReviewProfile selects a complete backend configuration for one review.
type ReviewProfile struct {
	Backend         string            `toml:"backend"`
	RequireExplicit bool              `toml:"require_explicit"`
	UseHostAuth     bool              `toml:"use_host_auth"`
	Command         string            `toml:"command"`
	Model           string            `toml:"model"`
	Effort          string            `toml:"effort"`
	SettingsFile    string            `toml:"settings_file"`
	PreCommand      []string          `toml:"pre_command"`
	UnsetEnv        []string          `toml:"unset_env"`
	Env             map[string]string `toml:"env"`
	ExtraArgs       []string          `toml:"extra_args"`
}

// ReviewAgyConfig configures the `agy` read-only review driver.
type ReviewAgyConfig struct {
	Command      string            `toml:"command"`
	UseHostAuth  bool              `toml:"-"`
	Model        string            `toml:"model"`
	SettingsFile string            `toml:"settings_file"`
	Env          map[string]string `toml:"env"`
	ExtraArgs    []string          `toml:"extra_args"`
	PreCommand   []string          `toml:"pre_command"`
}

// ReviewCodexConfig configures the `codex` read-only review driver.
type ReviewCodexConfig struct {
	Command   string            `toml:"command"`
	Model     string            `toml:"model"`
	Effort    string            `toml:"effort"`
	Profile   string            `toml:"profile"`
	Env       map[string]string `toml:"env"`
	ExtraArgs []string          `toml:"extra_args"`
}

// ReviewClaudeConfig configures the `claude` read-only review driver.
type ReviewClaudeConfig struct {
	Command   string            `toml:"command"`
	Model     string            `toml:"model"`
	Effort    string            `toml:"effort"`
	Env       map[string]string `toml:"env"`
	ExtraArgs []string          `toml:"extra_args"`
}

// SpawnConfig holds tier engine policy, the lead kind default, and launch settings for `herdarchy worker spawn`.
// Like review, it is accepted only in private.toml.
type SpawnConfig struct {
	TrustedRoots       []string `toml:"trusted_roots"`
	MetaAllowedKinds   []string `toml:"meta_allowed_kinds"`
	LeadAllowedKinds   []string `toml:"lead_allowed_kinds"`
	WorkerProfileOrder []string `toml:"worker_profile_order"`
	LeadProfileOrder   []string `toml:"lead_profile_order"`
	// LeadDefaultKind is used for Lead spawns when --kind is omitted.
	LeadDefaultKind string                         `toml:"lead_default_kind"`
	Claude          SpawnLaunch                    `toml:"claude"`
	Codex           SpawnLaunch                    `toml:"codex"`
	Agy             SpawnLaunch                    `toml:"agy"`
	TierArgs        map[string]map[string][]string `toml:"tier_args"`
	Profiles        map[string]SpawnProfile        `toml:"profiles"`
}

// SpawnLaunch configures how one agent kind is started. PreCommand runs
// before the pane is created and must succeed. Env is set in the new pane's
// shell, so the agent inherits it. UnsetEnv, set only by a profile, is removed
// from that shell before the agent starts. ExtraArgs come first in the agent's
// arguments, before the caller's AGENT_ARGS.
type SpawnLaunch struct {
	PreCommand []string          `toml:"pre_command"`
	UnsetEnv   []string          `toml:"-"`
	Env        map[string]string `toml:"env"`
	ExtraArgs  []string          `toml:"extra_args"`
}

// SpawnProfile configures a named launch and the agent kind it starts.
type SpawnProfile struct {
	Kind            string            `toml:"kind"`
	RequireExplicit bool              `toml:"require_explicit"`
	MaxConcurrent   *int              `toml:"max_concurrent"`
	Launcher        *string           `toml:"launcher"`
	PreCommand      []string          `toml:"pre_command"`
	UnsetEnv        []string          `toml:"unset_env"`
	Env             map[string]string `toml:"env"`
	ExtraArgs       []string          `toml:"extra_args"`
	SkipTierArgs    bool              `toml:"skip_tier_args"`
}

// Launch returns the profile's launch settings.
func (p SpawnProfile) Launch() SpawnLaunch {
	return SpawnLaunch{PreCommand: p.PreCommand, UnsetEnv: p.UnsetEnv, Env: p.Env, ExtraArgs: p.ExtraArgs}
}

// Profile returns the named launch profile, if configured.
func (s SpawnConfig) Profile(name string) (SpawnProfile, bool) {
	p, ok := s.Profiles[name]
	return p, ok
}

// For returns the launch settings for kind.
func (s SpawnConfig) For(kind string) SpawnLaunch {
	switch kind {
	case "claude":
		return s.Claude
	case "codex":
		return s.Codex
	case "agy":
		return s.Agy
	}
	return SpawnLaunch{}
}

// AllowsKind reports whether kind is allowed for the meta or lead tier.
// Unknown tiers and engine kinds fail closed.
func (s SpawnConfig) AllowsKind(tier, kind string) bool {
	var allowed []string
	switch tier {
	case "meta":
		allowed = s.MetaAllowedKinds
	case "lead":
		allowed = s.LeadAllowedKinds
	default:
		return false
	}
	for _, candidate := range allowed {
		if candidate == kind {
			return true
		}
	}
	return false
}

func (l SpawnLaunch) validate(path string) error {
	if len(l.PreCommand) > 0 && strings.TrimSpace(l.PreCommand[0]) == "" {
		return fmt.Errorf("%s.pre_command: the program must not be empty", path)
	}
	for k, v := range l.Env {
		if k == "" || strings.HasPrefix(k, "-") || strings.ContainsAny(k, "= ") || hasControl(k) || hasControl(v) {
			return fmt.Errorf("%s.env: invalid variable %q", path, k)
		}
	}
	if err := validateUnsetEnv(path, l.UnsetEnv, l.Env); err != nil {
		return err
	}
	for _, a := range append(append([]string(nil), l.PreCommand...), l.ExtraArgs...) {
		if hasControl(a) {
			return fmt.Errorf("%s: argument %q contains a control character", path, a)
		}
	}
	return nil
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// Handoff configures Meta and Lead tab placement; active role panes are protected.
type Handoff struct {
	MetaFirstTab bool `toml:"meta_first_tab"`
	LeadFirstTab bool `toml:"lead_first_tab"`
	// MetaTabLabel, when non-empty, renames Meta's tab to this label.
	MetaTabLabel string `toml:"meta_tab_label"`
}

// Naming configures generated role names.
type Naming struct {
	// Engines maps a model name or path.Match glob to the engine name used
	// in worker names, such as "model-c-*" = "gamma".
	Engines map[string]string `toml:"engines"`
}

// Hierarchy configures how strictly the tier rules are enforced.
type Hierarchy struct {
	// Mode is "warn" (the default) or "enforce".
	Mode string `toml:"mode"`
}

// Worker configures optional defaults enforced on `herdarchy worker spawn`
// and an added-line budget checked by `herdarchy gate pre-push`.
type Worker struct {
	DefaultModel          string `toml:"default_model"`
	DefaultEffort         string `toml:"default_effort"`
	DefaultPermissionMode string `toml:"default_permission_mode"`
	DiffBudget            int    `toml:"diff_budget"` // Maximum added lines; 0 disables the budget.
}

// Lint configures outbound text checks and the optional pre-push added-line budget override.
type Lint struct {
	DenylistFile string `toml:"denylist_file"`
	MaxDiffLines int    `toml:"max_diff_lines"` // Positive values override worker.diff_budget for gate pre-push.
}

// Mail configures optional mail integrations.
type Mail struct {
	// TaskCommand, when set, is run best-effort after mail commits that carry
	// a task_id: `<cmd> <status> --task ID --message ID --from ROLE --to ROLE -- <summary>`.
	TaskCommand                   string `toml:"task_command"`
	TransientRetryMax             *int   `toml:"transient_retry_max"`
	TransientRetryCooldownSeconds *int   `toml:"transient_retry_cooldown_seconds"`
}

func (m Mail) EffectiveTransientRetryMax() int {
	if m.TransientRetryMax == nil {
		return 2
	}
	return *m.TransientRetryMax
}

func (m Mail) EffectiveTransientRetryCooldown() time.Duration {
	if m.TransientRetryCooldownSeconds == nil {
		return 5 * time.Second
	}
	return time.Duration(*m.TransientRetryCooldownSeconds) * time.Second
}

func intPointer(v int) *int { return &v }

func boolPointer(v bool) *bool { return &v }

// Patrol configures `herdarchy patrol`.
type Patrol struct {
	// Leads are the agent names whose due time and stalls patrol checks.
	// Patrol also reports any agent that is blocked, Lead or not.
	Leads []string `toml:"leads"`
	// DueToken is the pane metadata token that holds a Lead's next due time.
	DueToken string `toml:"due_token"`
	// NoWaiterAfter is how long mail that wakes a role may stay unread
	// with no live waiter for the role's session before patrol reports it and
	// mail sweep nudges the role.
	NoWaiterAfter time.Duration `toml:"no_waiter_after"`
}

// Remote configures the SSH calls that patrol, mail sweep and mail sync make
// to remote hosts.
type Remote struct {
	// ConnectTimeoutSeconds is passed to ssh as ConnectTimeout. Each call's
	// command budget is added to it, so a connect failure always ends before
	// the call's own deadline.
	ConnectTimeoutSeconds int `toml:"connect_timeout_seconds"`
}

// Default returns the settings used when no file sets a key.
func Default() Config {
	return Config{
		Patrol: Patrol{
			DueToken:      "due",
			NoWaiterAfter: 10 * time.Minute,
		},
		Worker: Worker{
			DiffBudget: 400,
		},
		Gate: Gate{AutoMerge: AutoMergeGate{
			Repos: []string{}, DenyPaths: []string{}, MaxChangedLines: 400, RequireLiveEvidenceForCode: boolPointer(true),
		}},
		Remote: Remote{
			ConnectTimeoutSeconds: 15,
		},
		Hierarchy: Hierarchy{Mode: policy.ModeWarn},
		Spawn: SpawnConfig{
			TrustedRoots:     []string{},
			MetaAllowedKinds: []string{"agy", "claude"},
			LeadAllowedKinds: []string{"agy", "claude"},
		},
		Review: Review{
			DefaultBackend: "agy",
			TimeoutSeconds: 300,
			MaxPacketBytes: 160 * 1024,
			Agy: ReviewAgyConfig{
				Command: "agy",
			},
			Codex: ReviewCodexConfig{
				Command: "codex",
			},
		},
	}
}

// Load reads the config files in dir over the defaults and validates the result.
func Load(dir string) (Config, error) {
	cfg, _, err := load(dir, os.ReadFile)
	return cfg, err
}

// LoadProtected is Load for commands that need the deployment tables.
// private.toml must exist and be protected: no symbolic link on its path, a
// directory owned by the current user that others cannot write, and a file
// owned by the current user that others cannot access. A protection failure
// is a *ProtectionError; a missing private.toml wraps ErrNoPrivateFile.
func LoadProtected(dir string) (Config, error) {
	cfg, found, err := load(dir, readProtected)
	if err == nil && !found {
		err = fmt.Errorf("%s: %w", filepath.Join(dir, PrivateFile), ErrNoPrivateFile)
	}
	return cfg, err
}

// ProtectionError reports a config file that is not protected or that the
// operating system refused to read.
type ProtectionError struct{ Err error }

func (e *ProtectionError) Error() string { return e.Err.Error() }
func (e *ProtectionError) Unwrap() error { return e.Err }

func load(dir string, readPrivate func(string) ([]byte, error)) (Config, bool, error) {
	cfg := Default()
	public := filepath.Join(dir, PublicFile)
	md, _, err := decodeFile(public, os.ReadFile, &cfg)
	if err != nil {
		return Config{}, false, err
	}
	if md.IsDefined("review", "profiles") {
		return Config{}, false, fmt.Errorf("%s: review.profiles is accepted only in %s", public, PrivateFile)
	}
	for _, key := range deploymentKeys {
		if md.IsDefined(key) {
			return Config{}, false, fmt.Errorf("%s: %s is accepted only in %s", public, key, PrivateFile)
		}
	}
	for _, key := range []string{"review", "spawn", "briefs"} {
		if md.IsDefined(key) {
			return Config{}, false, fmt.Errorf("%s: %s is accepted only in %s", public, key, PrivateFile)
		}
	}
	privateMD, found, err := decodeFile(filepath.Join(dir, PrivateFile), readPrivate, &cfg)
	if err != nil {
		return Config{}, false, err
	}
	if err := validateReviewProfileFields(privateMD, cfg.Review.Profiles); err != nil {
		return Config{}, false, err
	}
	if err := cfg.validate(); err != nil {
		return Config{}, false, err
	}
	return cfg, found, nil
}

// decodeFile decodes the file at path into cfg and reports whether it
// exists. A missing file decodes nothing.
func decodeFile(path string, read func(string) ([]byte, error), cfg *Config) (toml.MetaData, bool, error) {
	data, err := read(path)
	if errors.Is(err, fs.ErrNotExist) {
		return toml.MetaData{}, false, nil
	}
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return toml.MetaData{}, true, &ProtectionError{Err: err}
		}
		return toml.MetaData{}, true, err
	}
	md, err := toml.Decode(string(data), cfg)
	if err != nil {
		return md, true, fmt.Errorf("%s: %w", path, err)
	}
	if extra := md.Undecoded(); len(extra) > 0 {
		keys := make([]string, len(extra))
		for i, k := range extra {
			keys[i] = k.String()
		}
		return md, true, fmt.Errorf("%s: unknown keys: %s", path, strings.Join(keys, ", "))
	}
	return md, true, nil
}

// readProtected reads path after checking its protection, through one open
// that does not follow a symbolic link.
func readProtected(path string) ([]byte, error) {
	if err := safefs.NoSymlinks(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		return nil, &ProtectionError{Err: err}
	}
	dir := filepath.Dir(path)
	fi, err := os.Lstat(dir)
	if err == nil {
		err = safefs.Owned(dir, fi, true, 0o022)
	}
	if err != nil {
		return nil, &ProtectionError{Err: err}
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		return nil, &ProtectionError{Err: err}
	}
	defer f.Close()
	fi, err = f.Stat()
	if err == nil {
		err = safefs.Owned(path, fi, false, 0o077)
	}
	if err != nil {
		return nil, &ProtectionError{Err: err}
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, &ProtectionError{Err: err}
	}
	return data, nil
}

func (c Config) validate() error {
	if v := c.Mail.TransientRetryMax; v != nil && (*v < 0 || *v > 5) {
		return fmt.Errorf("mail.transient_retry_max must be between 0 and 5, got %d", *v)
	}
	if v := c.Mail.TransientRetryCooldownSeconds; v != nil && (*v < 0 || *v > 300) {
		return fmt.Errorf("mail.transient_retry_cooldown_seconds must be between 0 and 300, got %d", *v)
	}
	for name, dir := range c.Gate.ChezmoiSources {
		if strings.TrimSpace(dir) == "" {
			return fmt.Errorf("gate.chezmoi_sources.%s must not be empty", name)
		}
	}
	if err := c.Gate.AutoMerge.validate(); err != nil {
		return err
	}
	p := c.Patrol
	for _, name := range p.Leads {
		if strings.TrimSpace(name) == "" {
			return errors.New("patrol.leads: names must not be empty")
		}
	}
	if strings.TrimSpace(p.DueToken) == "" {
		return errors.New("patrol.due_token must not be empty")
	}
	if p.NoWaiterAfter <= 0 {
		return fmt.Errorf("patrol.no_waiter_after must be positive, got %s", p.NoWaiterAfter)
	}
	if c.Remote.ConnectTimeoutSeconds < 1 {
		return fmt.Errorf("remote.connect_timeout_seconds must be at least 1, got %d", c.Remote.ConnectTimeoutSeconds)
	}
	if c.Worker.DiffBudget < 0 {
		return fmt.Errorf("worker.diff_budget must be >= 0, got %d", c.Worker.DiffBudget)
	}
	if c.Lint.MaxDiffLines < 0 {
		return fmt.Errorf("lint.max_diff_lines must be >= 0, got %d", c.Lint.MaxDiffLines)
	}
	switch strings.ToLower(strings.TrimSpace(c.Review.DefaultBackend)) {
	case "", "agy", "codex", "claude":
	default:
		return fmt.Errorf("review.default_backend must be agy, codex, or claude, got %q", c.Review.DefaultBackend)
	}
	if c.Review.TimeoutSeconds < 0 {
		return fmt.Errorf("review.timeout_seconds must be >= 0, got %d", c.Review.TimeoutSeconds)
	}
	if c.Review.MaxPacketBytes < 0 {
		return fmt.Errorf("review.max_packet_bytes must be >= 0, got %d", c.Review.MaxPacketBytes)
	}
	if err := validateReviewProfiles(c.Review.Profiles, c.Review.ProfileOrder); err != nil {
		return err
	}
	if err := validateAllowedKinds("spawn.meta_allowed_kinds", c.Spawn.MetaAllowedKinds); err != nil {
		return err
	}
	if err := validateAllowedKinds("spawn.lead_allowed_kinds", c.Spawn.LeadAllowedKinds); err != nil {
		return err
	}
	for _, root := range c.Spawn.TrustedRoots {
		if strings.TrimSpace(root) == "" || hasControl(root) {
			return errors.New("spawn.trusted_roots entries must be non-empty paths without control characters")
		}
	}
	switch c.Spawn.LeadDefaultKind {
	case "", "agy", "claude", "codex":
	default:
		return fmt.Errorf("spawn.lead_default_kind must be agy, claude, or codex, got %q", c.Spawn.LeadDefaultKind)
	}
	if c.Spawn.LeadDefaultKind != "" && !c.Spawn.AllowsKind("lead", c.Spawn.LeadDefaultKind) {
		return fmt.Errorf("spawn.lead_default_kind %q must be present in spawn.lead_allowed_kinds", c.Spawn.LeadDefaultKind)
	}
	for _, kind := range []string{"claude", "codex", "agy"} {
		if err := c.Spawn.For(kind).validate("spawn." + kind); err != nil {
			return err
		}
	}
	for name, profile := range c.Spawn.Profiles {
		path := fmt.Sprintf("spawn.profiles.%q", name)
		if name == "" || hasControl(name) {
			return fmt.Errorf("spawn.profiles: invalid profile name %q", name)
		}
		if profile.MaxConcurrent != nil && *profile.MaxConcurrent < 0 {
			return fmt.Errorf("%s.max_concurrent must be >= 0, got %d", path, *profile.MaxConcurrent)
		}
		switch profile.Kind {
		case "claude", "codex", "agy":
		default:
			return fmt.Errorf("%s.kind must be claude, codex, or agy, got %q", path, profile.Kind)
		}
		if err := profile.Launch().validate(path); err != nil {
			return err
		}
		if profile.Launcher != nil {
			launcher := *profile.Launcher
			switch {
			case launcher == "":
				return fmt.Errorf("%s.launcher: path must not be empty", path)
			case !filepath.IsAbs(launcher):
				return fmt.Errorf("%s.launcher: path must be absolute", path)
			case hasControl(launcher):
				return fmt.Errorf("%s.launcher: path must not contain a control character", path)
			}
		}
	}
	if err := validateSpawnProfileOrder("spawn.worker_profile_order", c.Spawn.WorkerProfileOrder, c.Spawn.Profiles, nil); err != nil {
		return err
	}
	if err := validateSpawnProfileOrder("spawn.lead_profile_order", c.Spawn.LeadProfileOrder, c.Spawn.Profiles, func(kind string) bool {
		return c.Spawn.AllowsKind("lead", kind)
	}); err != nil {
		return err
	}
	tiers := make([]string, 0, len(c.Spawn.TierArgs))
	for tier := range c.Spawn.TierArgs {
		tiers = append(tiers, tier)
	}
	sort.Strings(tiers)
	for _, tier := range tiers {
		if tier != "lead" && tier != "meta" {
			return fmt.Errorf("spawn.tier_args.%s: tier must be lead or meta", tier)
		}
		kinds := c.Spawn.TierArgs[tier]
		for _, kind := range []string{"claude", "codex", "agy"} {
			for _, arg := range kinds[kind] {
				if hasControl(arg) {
					return fmt.Errorf("spawn.tier_args.%s.%s: argument contains a control character", tier, kind)
				}
			}
		}
		unknownKinds := make([]string, 0, len(kinds))
		for kind := range kinds {
			if kind != "claude" && kind != "codex" && kind != "agy" {
				unknownKinds = append(unknownKinds, kind)
			}
		}
		sort.Strings(unknownKinds)
		if len(unknownKinds) > 0 {
			return fmt.Errorf("spawn.tier_args.%s.%s: unknown agent kind", tier, unknownKinds[0])
		}
	}
	if trimmed := strings.TrimSpace(c.Handoff.MetaTabLabel); trimmed != "" {
		if strings.HasPrefix(trimmed, "-") {
			return fmt.Errorf("handoff.meta_tab_label must not start with '-'")
		}
		for _, r := range trimmed {
			if r < 0x20 || r == 0x7f {
				return fmt.Errorf("handoff.meta_tab_label contains control character")
			}
		}
	}
	if err := policy.ValidEngines(c.Naming.Engines); err != nil {
		return err
	}
	if err := policy.ValidMode(c.Hierarchy.Mode); err != nil {
		return err
	}
	return c.validateDeployment()
}

func validateReviewProfileFields(md toml.MetaData, profiles map[string]ReviewProfile) error {
	for name, profile := range profiles {
		backend := strings.ToLower(strings.TrimSpace(profile.Backend))
		var unsupported []string
		switch backend {
		case "agy":
			unsupported = []string{"effort"}
		case "codex", "claude":
			unsupported = []string{"settings_file", "pre_command", "use_host_auth"}
		default:
			continue
		}
		for _, field := range unsupported {
			if md.IsDefined("review", "profiles", name, field) {
				return fmt.Errorf("review.profiles.%s.%s cannot be used with backend %q", name, field, backend)
			}
		}
	}
	return nil
}

func validateReviewProfiles(profiles map[string]ReviewProfile, order []string) error {
	seen := make(map[string]bool, len(order))
	for _, name := range order {
		if _, ok := profiles[name]; !ok || seen[name] {
			return fmt.Errorf("review.profile_order contains an unknown or repeated name %q", name)
		}
		seen[name] = true
	}
	for name, profile := range profiles {
		if strings.TrimSpace(name) == "" {
			return errors.New("review.profiles name must not be empty")
		}
		if hasControl(name) {
			return fmt.Errorf("review.profiles.%q name contains a control character", name)
		}
		backend := strings.ToLower(strings.TrimSpace(profile.Backend))
		switch backend {
		case "agy", "codex", "claude":
		default:
			return fmt.Errorf("review.profiles.%s.backend must be agy, codex, or claude", name)
		}
		if profile.UseHostAuth && backend != "agy" {
			return fmt.Errorf("review.profiles.%s.use_host_auth requires backend \"agy\"", name)
		}
		for key := range profile.Env {
			if !validEnvironmentName(key) {
				return fmt.Errorf("review.profiles.%s.env has invalid variable name %q", name, key)
			}
		}
		if err := validateUnsetEnv("review.profiles."+name, profile.UnsetEnv, profile.Env); err != nil {
			return err
		}
		for _, key := range profile.UnsetEnv {
			if key == "HERDARCHY_REVIEW" || backend == "agy" && (key == "HOME" || key == "XDG_CONFIG_HOME" || key == "XDG_STATE_HOME") {
				return fmt.Errorf("review.profiles.%s.unset_env cannot remove %s required for review isolation", name, key)
			}
		}
	}
	return nil
}

func validateSpawnProfileOrder(path string, order []string, profiles map[string]SpawnProfile, allowKind func(string) bool) error {
	seen := make(map[string]bool, len(order))
	for _, name := range order {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("%s entries must not be empty", path)
		}
		profile, ok := profiles[name]
		if !ok {
			return fmt.Errorf("%s contains unknown profile %q", path, name)
		}
		if seen[name] {
			return fmt.Errorf("%s contains repeated profile %q", path, name)
		}
		seen[name] = true
		if allowKind != nil && !allowKind(profile.Kind) {
			return fmt.Errorf("%s profile %q kind %q must be present in spawn.lead_allowed_kinds", path, name, profile.Kind)
		}
	}
	return nil
}

func validateUnsetEnv(path string, unset []string, env map[string]string) error {
	for _, key := range unset {
		if !validEnvironmentName(key) {
			return fmt.Errorf("%s.unset_env has invalid variable name %q", path, key)
		}
		if _, ok := env[key]; ok {
			return fmt.Errorf("%s variable %q is set in both env and unset_env", path, key)
		}
	}
	return nil
}

func validEnvironmentName(name string) bool {
	if name == "" || !(name[0] == '_' || name[0] >= 'A' && name[0] <= 'Z' || name[0] >= 'a' && name[0] <= 'z') {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if !(c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func validateAllowedKinds(name string, kinds []string) error {
	if len(kinds) == 0 {
		return fmt.Errorf("%s must contain at least one engine kind", name)
	}
	for _, kind := range kinds {
		switch kind {
		case "agy", "claude", "codex":
		default:
			return fmt.Errorf("%s must contain only agy, claude, or codex, got %q", name, kind)
		}
	}
	return nil
}
