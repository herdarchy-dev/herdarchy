package patrol

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
)

// LivenessIssue reports a broken, untrusted, or silent enforcer (R3).
type LivenessIssue struct {
	Kind    string
	Subject string
	PaneID  string
	Title   string
	Detail  string
}

const (
	// KindEnforcerDown reports a hook or gate that is untrusted or never ran.
	KindEnforcerDown = "enforcer_down"
	// RoleLivenessGrace avoids false positives immediately after worker spawn.
	RoleLivenessGrace = 5 * time.Minute
)

// KindHookTrustStale reports Codex plugin hook approval for since-changed contents.
const KindHookTrustStale = "hook_trust_stale"

// KindDisallowedEngine flags an active Meta or Lead outside its engine allowlist.
const KindDisallowedEngine = "disallowed_engine"

// TierEngineRole is the role identity needed to check a running tier's engine.
type TierEngineRole struct{ Role, Tier, Engine, PaneID string }

// CheckTierEnginePolicy reports active Meta or Lead roles using a disallowed engine.
func CheckTierEnginePolicy(spawn config.SpawnConfig, roles []TierEngineRole) []LivenessIssue {
	var issues []LivenessIssue
	for _, role := range roles {
		if role.Role == "" || (role.Tier != "meta" && role.Tier != "lead") || spawn.AllowsKind(role.Tier, role.Engine) {
			continue
		}
		allowed := spawn.MetaAllowedKinds
		if role.Tier == "lead" {
			allowed = spawn.LeadAllowedKinds
		}
		engine := role.Engine
		if engine == "" {
			engine = "unknown"
		}
		subject := Printable(role.Role)
		issues = append(issues, LivenessIssue{
			Kind:    KindDisallowedEngine,
			Subject: subject,
			PaneID:  Printable(role.PaneID),
			Title:   fmt.Sprintf("%s runs disallowed engine %s", subject, Printable(engine)),
			Detail:  fmt.Sprintf("Active %s role runs engine %s; spawn.%s_allowed_kinds is [%s]. Use handoff to move it to an allowed engine or update the private allowlist.", role.Tier, Printable(engine), role.Tier, strings.Join(allowed, ", ")),
		})
	}
	return issues
}

// CheckCodexPluginHookTrust inspects $CODEX_HOME/config.toml (or ~/.codex/config.toml)
// when the herdarchy@herdarchy Codex plugin is enabled, and flags any missing or
// empty trusted_hash entries so untrusted Codex plugin hooks never fail silently.
// It also flags approvals bound to plugin contents that have changed since.
func CheckCodexPluginHookTrust(home, codexHome string) []LivenessIssue {
	cfgDir := codexHome
	if cfgDir == "" && home != "" {
		cfgDir = filepath.Join(home, ".codex")
	}
	if cfgDir == "" {
		return nil
	}
	cfgPath := filepath.Join(cfgDir, "config.toml")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return nil
	}
	var doc struct {
		Plugins map[string]struct {
			Enabled bool `toml:"enabled"`
		} `toml:"plugins"`
		Hooks struct {
			State map[string]struct {
				Enabled            *bool  `toml:"enabled"`
				TrustedHash        string `toml:"trusted_hash"`
				TrustedContentHash string `toml:"trusted_content_hash"`
			} `toml:"state"`
		} `toml:"hooks"`
	}
	if _, err := toml.Decode(string(raw), &doc); err != nil {
		return nil
	}
	plugin, ok := doc.Plugins[codexPluginID]
	if !ok || !plugin.Enabled {
		return nil
	}
	root := codexActivePluginRoot(cfgDir)
	keys, err := codexPluginHookKeys(root)
	if err != nil {
		return []LivenessIssue{{Kind: KindEnforcerDown, Subject: "codex-hooks", Title: "Codex herdarchy plugin hooks unreadable",
			Detail: fmt.Sprintf("Cannot read the installed herdarchy plugin hooks under %s: %v.", cfgDir, err)}}
	}
	current, hashErr := codexPluginContentHash(root)
	var missing, stale []string
	for _, key := range keys {
		ev := strings.Split(key, ":")[2]
		st, found := doc.Hooks.State[key]
		disabled := st.Enabled != nil && !*st.Enabled
		if !found || disabled || strings.TrimSpace(st.TrustedHash) == "" {
			missing = append(missing, ev)
			continue
		}
		if hashErr == nil && st.TrustedContentHash != "" && st.TrustedContentHash != current {
			stale = append(stale, ev)
		}
	}
	var issues []LivenessIssue
	if hashErr != nil {
		issues = append(issues, LivenessIssue{Kind: KindEnforcerDown, Subject: "codex-hooks", Title: "Codex herdarchy plugin cannot be fingerprinted", Detail: fmt.Sprintf("Codex skips hooks of a plugin it cannot fingerprint: %v.", hashErr)})
	}
	if len(stale) > 0 {
		issues = append(issues, LivenessIssue{
			Kind:    KindHookTrustStale,
			Subject: "codex-hooks",
			Title:   fmt.Sprintf("Codex herdarchy plugin hook approval is stale (%d/%d)", len(stale), len(keys)),
			Detail: fmt.Sprintf("The plugin at %s changed after its hooks were approved (%s); its hooks fail with \"plugin contents changed\". "+
				"Re-approve them, then restart every running Codex session: re-approving alone does not fix a running session.", root, strings.Join(stale, ", ")),
		})
	}
	if len(missing) == 0 {
		return issues
	}
	return append(issues, LivenessIssue{
		Kind:    KindEnforcerDown,
		Subject: "codex-hooks",
		Title:   fmt.Sprintf("Codex herdarchy plugin hooks untrusted (%d/%d)", len(missing), len(keys)),
		Detail:  fmt.Sprintf("Untrusted or unapproved plugin hooks in %s: %s. Open Codex once to approve them (or update [hooks.state]).", cfgPath, strings.Join(missing, ", ")),
	})
}

// TrackedRoleLiveness is the minimal active role metadata needed for R3 checks.
type TrackedRoleLiveness struct {
	Role      string
	PaneID    string
	CreatedAt time.Time
}

// CheckLiveRoleEnforcers flags tracked active roles that are live in herdr
// past RoleLivenessGrace yet have zero recorded enforcer_events in the store.
func CheckLiveRoleEnforcers(agents []herdr.Agent, tracked []TrackedRoleLiveness, seen map[string]time.Time, now time.Time) []LivenessIssue {
	liveByName := make(map[string]herdr.Agent, len(agents))
	for _, a := range agents {
		if a.Name != "" {
			liveByName[a.Name] = a
		}
	}
	var issues []LivenessIssue
	for _, tr := range tracked {
		if tr.Role == "" {
			continue
		}
		ag, live := liveByName[tr.Role]
		if !live {
			continue
		}
		if tr.CreatedAt.IsZero() || now.Sub(tr.CreatedAt) < RoleLivenessGrace {
			continue
		}
		if lastSeen, ok := seen[tr.Role]; ok && !lastSeen.Before(tr.CreatedAt) {
			continue
		}
		pane := ag.PaneID
		if pane == "" {
			pane = tr.PaneID
		}
		issues = append(issues, LivenessIssue{
			Kind:    KindEnforcerDown,
			Subject: tr.Role,
			PaneID:  pane,
			Title:   fmt.Sprintf("%s has no hook events recorded", tr.Role),
			Detail:  fmt.Sprintf("Role %s (pane %s) has been active since %s with 0 enforcer events; verify its agent hooks are loaded and trusted.", tr.Role, pane, tr.CreatedAt.UTC().Format(DueLayout)),
		})
	}
	return issues
}
