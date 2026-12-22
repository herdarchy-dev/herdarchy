package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/safefs"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/tabtitle"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

type tabTitleCache struct {
	SessionID       string `json:"session_id"`
	Event           string `json:"event"`
	LastLabel       string `json:"last_label"`
	LastActiveTitle string `json:"last_active_title"`
}

type tabTitleHookPayload struct {
	HookEventName string `json:"hook_event_name"`
	SessionID     string `json:"session_id"`
	AgentID       string `json:"agent_id"`
	Prompt        string `json:"prompt"`
	CWD           string `json:"cwd"`
}

func newRoleTabTitleCmd(env Env) *cobra.Command {
	var herdrEvent bool
	cmd := &cobra.Command{
		Use:   "tab-title",
		Short: "Update the owning Herdr tab label from hook stdin or lifecycle events",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if herdrEvent {
				runTabTitleHerdrEvent(cmd.Context(), env)
				return nil
			}
			runTabTitleHook(cmd.Context(), env)
			return nil
		},
	}
	cmd.Flags().BoolVar(&herdrEvent, "herdr-event", false, "sync cached labels from herdr pane lifecycle status")
	return markInternal(cmd)
}

func runTabTitleHook(ctx context.Context, env Env) {
	if env.Getenv("HERDR_ENV") != "1" || env.Stdin == nil {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(env.Stdin, 1<<20+1))
	if err != nil || len(raw) > 1<<20 {
		return
	}
	var payload tabTitleHookPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return
	}
	if payload.AgentID != "" || payload.SessionID == "" {
		return
	}
	switch payload.HookEventName {
	case "UserPromptSubmit", "PostToolUse", "Stop":
	default:
		return
	}
	cacheFile, err := tabTitleCachePath(env.Getenv, payload.SessionID, true)
	if err != nil {
		return
	}
	_ = withTabTitleLock(cacheFile, func() error {
		state := loadTabTitleCache(cacheFile)
		if payload.HookEventName == "PostToolUse" && state.Event == "Stop" {
			return nil
		}
		client := herdr.Client{Runner: env.Runner}
		pane, err := client.PaneCurrent(ctx)
		if err != nil || pane.AgentSession == nil || pane.AgentSession.Value != payload.SessionID {
			return nil
		}
		tab, err := client.TabGet(ctx, pane.TabID)
		if err != nil {
			return nil
		}
		var roleName, roleTier, roleTitleText string
		if stateRoot, err := xdg.StateDir(env.Getenv); err == nil {
			if data, found, err := store.RoleTitleForPane(ctx, stateRoot, pane.PaneID); err == nil && found {
				roleName = data.Role
				roleTier = data.Tier
				roleTitleText = roleTitle(data.Role, data.AskBody)
			}
		}
		if !tabtitle.CanReplace(tab.Label, state.LastLabel, roleName, roleTier) {
			return nil
		}
		title := tabtitle.ResolveTitle(roleTitleText, pane.TerminalTitleStripped, state.LastActiveTitle, payload.HookEventName, payload.Prompt, payload.CWD)
		label := tabtitle.FormatLabel(payload.HookEventName, pane.Status, title, roleTier)
		if tab.Label != label {
			if err := client.TabRename(ctx, pane.TabID, label); err != nil {
				return nil
			}
		}
		state.SessionID = payload.SessionID
		state.Event = payload.HookEventName
		state.LastLabel = label
		state.LastActiveTitle = title
		saveTabTitleCache(cacheFile, state)
		return nil
	})
}

func runTabTitleHerdrEvent(ctx context.Context, env Env) {
	notifyBlockedRolesBestEffort(ctx, env)
	client := herdr.Client{Runner: env.Runner}
	panes, err := client.PaneList(ctx, "")
	if err != nil {
		return
	}
	stateRoot, stateErr := xdg.StateDir(env.Getenv)
	activeLeads := map[string]store.RoleRecord{}
	if stateErr == nil {
		if d, f := loadDeployment(env); f == nil {
			_ = store.Read(ctx, d.root, func(s *store.Snapshot) error {
				roles, rerr := s.Roles()
				if rerr != nil {
					return rerr
				}
				for _, r := range roles {
					if r.State == store.RoleActive && (r.Tier == store.TierMeta || r.Tier == store.TierLead) && r.PaneID != "" {
						activeLeads[r.PaneID] = r
					}
				}
				return nil
			})
		}
	}
	for _, pane := range panes {
		repairedLead := false
		if rec, ok := activeLeads[pane.PaneID]; ok && pane.TabID != "" {
			if tab, terr := client.TabGet(ctx, pane.TabID); terr == nil && needsTrackedTabTitleRepair(tab.Label, rec.Role, rec.Tier) {
				title := roleTitle(rec.Role, "")
				if data, found, rerr := store.RoleTitleForPane(ctx, stateRoot, pane.PaneID); rerr == nil && found {
					title = roleTitle(data.Role, data.AskBody)
				}
				event := "Stop"
				if pane.Status == string(herdr.Working) {
					event = "PostToolUse"
				}
				label := tabtitle.FormatLabel(event, pane.Status, title, rec.Tier)
				if label != tab.Label {
					if err := client.TabRename(ctx, pane.TabID, label); err == nil {
						repairedLead = true
						if pane.AgentSession != nil && pane.AgentSession.Value != "" {
							if cacheFile, cerr := tabTitleCachePath(env.Getenv, pane.AgentSession.Value, true); cerr == nil {
								_ = withTabTitleLock(cacheFile, func() error {
									state := loadTabTitleCache(cacheFile)
									state.SessionID = pane.AgentSession.Value
									state.Event = event
									state.LastLabel = label
									state.LastActiveTitle = tabtitle.CleanText(title)
									saveTabTitleCache(cacheFile, state)
									return nil
								})
							}
						}
					}
				}
			}
		}
		if repairedLead || pane.AgentSession == nil || pane.AgentSession.Value == "" {
			continue
		}
		if pane.Status != string(herdr.Blocked) && pane.Status != string(herdr.Working) {
			continue
		}
		sessionID := pane.AgentSession.Value
		cacheFile, err := tabTitleCachePath(env.Getenv, sessionID, false)
		if err != nil {
			continue
		}
		if _, err := os.Stat(cacheFile); err != nil {
			continue
		}
		_ = withTabTitleLock(cacheFile, func() error {
			state := loadTabTitleCache(cacheFile)
			label := tabtitle.LifecycleLabel(pane.Status, state.LastLabel, state.LastActiveTitle)
			if label == "" {
				return nil
			}
			tab, err := client.TabGet(ctx, pane.TabID)
			if err != nil || !tabtitle.CanReplace(tab.Label, state.LastLabel, "", "") || tab.Label == label {
				return nil
			}
			if err := client.TabRename(ctx, pane.TabID, label); err != nil {
				return nil
			}
			state.LastLabel = label
			saveTabTitleCache(cacheFile, state)
			return nil
		})
	}
}

func tabTitleCachePath(getenv func(string) string, sessionID string, mkdir bool) (string, error) {
	root, err := xdg.CacheDir(getenv)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "tab-title")
	if mkdir {
		if err := safefs.PrivateDir(dir); err != nil {
			return "", err
		}
	}
	sum := sha256.Sum256([]byte(sessionID))
	return filepath.Join(dir, hex.EncodeToString(sum[:])+".json"), nil
}

func withTabTitleLock(path string, fn func() error) error {
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return fn()
}

func loadTabTitleCache(path string) tabTitleCache {
	data, err := os.ReadFile(path)
	if err != nil {
		return tabTitleCache{}
	}
	var state tabTitleCache
	if err := json.Unmarshal(data, &state); err != nil {
		return tabTitleCache{}
	}
	return state
}

func saveTabTitleCache(path string, state tabTitleCache) {
	data, err := json.Marshal(state)
	if err != nil {
		return
	}
	_ = safefs.WritePrivateFile(path, "tab-title-*.tmp", data)
}
