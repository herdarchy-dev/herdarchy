package patrol

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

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

var expectedCodexPluginHookKeys = []string{
	"herdarchy@herdarchy:hooks/codex-hooks.json:session_start:0:0",
	"herdarchy@herdarchy:hooks/codex-hooks.json:user_prompt_submit:0:0",
	"herdarchy@herdarchy:hooks/codex-hooks.json:stop:0:0",
	"herdarchy@herdarchy:hooks/codex-hooks.json:interrupt:0:0",
	"herdarchy@herdarchy:hooks/codex-hooks.json:post_model_request:0:0",
}

// CheckCodexPluginHookTrust inspects $CODEX_HOME/config.toml (or ~/.codex/config.toml)
// when the herdarchy@herdarchy Codex plugin is enabled, and flags any missing or
// empty trusted_hash entries so untrusted Codex plugin hooks never fail silently.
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
				Enabled     *bool  `toml:"enabled"`
				TrustedHash string `toml:"trusted_hash"`
			} `toml:"state"`
		} `toml:"hooks"`
	}
	if _, err := toml.Decode(string(raw), &doc); err != nil {
		return nil
	}
	plugin, ok := doc.Plugins["herdarchy@herdarchy"]
	if !ok || !plugin.Enabled {
		return nil
	}
	var missing []string
	for _, key := range expectedCodexPluginHookKeys {
		st, found := doc.Hooks.State[key]
		disabled := st.Enabled != nil && !*st.Enabled
		if !found || disabled || strings.TrimSpace(st.TrustedHash) == "" {
			// Extract short event name for readable detail.
			parts := strings.Split(key, ":")
			ev := key
			if len(parts) >= 3 {
				ev = parts[2]
			}
			missing = append(missing, ev)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	slices.Sort(missing)
	return []LivenessIssue{{
		Kind:    KindEnforcerDown,
		Subject: "codex-hooks",
		Title:   fmt.Sprintf("Codex herdarchy plugin hooks untrusted (%d/%d)", len(missing), len(expectedCodexPluginHookKeys)),
		Detail:  fmt.Sprintf("Untrusted or unapproved plugin hooks in %s: %s. Open Codex once to approve them (or update [hooks.state]).", cfgPath, strings.Join(missing, ", ")),
	}}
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
