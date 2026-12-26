package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/safefs"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/tabtitle"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

type tabTitleCache struct {
	PaneID          string `json:"pane_id,omitempty"`
	SessionID       string `json:"session_id"`
	Event           string `json:"event"`
	LastLabel       string `json:"last_label"`
	LastActiveTitle string `json:"last_active_title"`
}

type tabTitleHookPayload struct {
	HookEventName    string `json:"hook_event_name"`
	SessionID        string `json:"session_id"`
	AgentID          string `json:"agent_id"`
	Prompt           string `json:"prompt"`
	CWD              string `json:"cwd"`
	InvocationNum    int    `json:"invocationNum"`
	ConversationID   string `json:"conversationId"`
	AgyHookEventName string `json:"hookEventName"`
	LastUserInput    string `json:"lastUserInput"`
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
	if payload.SessionID == "" {
		payload.SessionID = payload.ConversationID
	}
	if payload.HookEventName == "" {
		payload.HookEventName = payload.AgyHookEventName
	}
	if payload.Prompt == "" {
		payload.Prompt = payload.LastUserInput
	}
	syncTabTitleHook(ctx, env, payload)
}

func syncTabTitleHook(ctx context.Context, env Env, payload tabTitleHookPayload) {
	if payload.AgentID != "" || payload.SessionID == "" {
		return
	}
	if payload.HookEventName == "PreInvocation" && payload.InvocationNum > 0 {
		return
	}
	switch payload.HookEventName {
	case "UserPromptSubmit", "PreInvocation", "PostToolUse", "Stop", "StopFailure", "APIError", "ModelRequestOK":
	default:
		return
	}
	client := herdr.Client{Runner: env.Runner}
	pane, err := client.PaneCurrent(ctx)
	if err != nil || pane.PaneID == "" || pane.AgentSession == nil || pane.AgentSession.Value != payload.SessionID {
		return
	}
	cacheFile, err := tabTitleCachePath(env.Getenv, pane.PaneID, payload.SessionID, true)
	if err != nil {
		return
	}
	_ = withTabTitleLock(cacheFile, func() error {
		state := loadTabTitleCache(cacheFile, pane.PaneID)
		if payload.HookEventName == "PostToolUse" &&
			(state.Event == "Stop" || state.Event == "StopFailure" || state.Event == "APIError") {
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
				roleTitleText = roleTitle(data.Role, data.AskBody, data.Tier)
			}
		}
		if pane.Tokens[consultToken] == "1" {
			roleName, roleTier, roleTitleText = "", "consult", strings.TrimSpace(pane.Tokens[consultTitleToken])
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
		state.PaneID = pane.PaneID
		state.SessionID = payload.SessionID
		state.Event = payload.HookEventName
		state.LastLabel = label
		state.LastActiveTitle = title
		saveTabTitleCache(cacheFile, state)
		return nil
	})
}

func syncTabTitleBestEffort(ctx context.Context, env Env, sessionID, event string) {
	if env.Getenv == nil || env.Getenv("HERDR_ENV") != "1" || env.Getenv("HERDR_PANE_ID") == "" {
		return
	}
	syncTabTitleHook(ctx, env, tabTitleHookPayload{HookEventName: event, SessionID: sessionID})
}

func clearTabTitleAPIErrorBestEffort(ctx context.Context, env Env, sessionID string) {
	if env.Getenv == nil || env.Getenv("HERDR_ENV") != "1" || env.Getenv("HERDR_PANE_ID") == "" || sessionID == "" {
		return
	}
	paneID := env.Getenv("HERDR_PANE_ID")
	cacheFile, err := tabTitleCachePath(env.Getenv, paneID, sessionID, false)
	if err != nil {
		return
	}
	if _, err := os.Stat(cacheFile); err != nil || loadTabTitleCache(cacheFile, paneID).Event != "APIError" {
		return
	}
	syncTabTitleHook(ctx, env, tabTitleHookPayload{HookEventName: "ModelRequestOK", SessionID: sessionID})
}

func syncConsultTabTitle(ctx context.Context, env Env, paneID string, clear, force bool) {
	client := herdr.Client{Runner: env.Runner}
	panes, err := client.PaneList(ctx, "")
	if err != nil {
		return
	}
	var pane herdr.Pane
	for _, candidate := range panes {
		if candidate.PaneID == paneID {
			pane = candidate
			break
		}
	}
	if pane.PaneID == "" || pane.TabID == "" {
		return
	}
	tab, err := client.TabGet(ctx, pane.TabID)
	if err != nil {
		return
	}
	if clear {
		if strings.HasPrefix(tab.Label, "💬 ") && tabtitle.CanReplace(tab.Label, "", "", "consult") {
			_ = client.TabRename(ctx, pane.TabID, strings.TrimPrefix(tab.Label, "💬 "))
		}
		return
	}
	if !force && !tabtitle.CanReplace(tab.Label, "", "", "consult") {
		return
	}
	title := tabtitle.ResolveTitle(strings.TrimSpace(pane.Tokens[consultTitleToken]), pane.TerminalTitleStripped, tabtitle.UsefulTerminalTitle(tab.Label), "", "", pane.CWD)
	status := pane.Status
	if status == "" || status == string(herdr.Unknown) {
		status = string(herdr.Idle)
	}
	label := tabtitle.FormatLabel("", status, title, "consult")
	if tab.Label != label {
		if err := client.TabRename(ctx, pane.TabID, label); err != nil {
			return
		}
	}
	cacheManagedTabTitle(env, pane.PaneID, pane.AgentSession, label, title, status)
}

func syncHandoffTabTitle(ctx context.Context, env Env, root string, rec store.RoleRecord, session *herdr.AgentSession, status, tabID string) {
	if tabID == "" {
		return
	}
	title := roleTitle(rec.Role, "", rec.Tier)
	if data, found, err := store.RoleTitleForPane(ctx, root, rec.PaneID); err == nil && found {
		title = roleTitle(data.Role, data.AskBody, data.Tier)
	}
	event := ""
	if status == "" {
		event = "Stop"
	}
	label := tabtitle.FormatLabel(event, status, title, rec.Tier)
	if err := (herdr.Client{Runner: env.Runner}).TabRename(ctx, tabID, label); err != nil {
		return
	}
	cacheManagedTabTitle(env, rec.PaneID, session, label, title, status)
}

func cacheManagedTabTitle(env Env, paneID string, session *herdr.AgentSession, label, title, status string) {
	if paneID == "" || session == nil || strings.TrimSpace(session.Value) == "" || env.Getenv == nil {
		return
	}
	cacheFile, err := tabTitleCachePath(env.Getenv, paneID, session.Value, true)
	if err != nil {
		return
	}
	_ = withTabTitleLock(cacheFile, func() error {
		state := loadTabTitleCache(cacheFile, paneID)
		state.PaneID = paneID
		state.SessionID = session.Value
		state.Event = status
		state.LastLabel = label
		state.LastActiveTitle = title
		saveTabTitleCache(cacheFile, state)
		return nil
	})
}

type trackedTabTitle struct {
	record   store.RoleRecord
	apiError bool
	session  string
}

func runTabTitleHerdrEvent(ctx context.Context, env Env) {
	notifyBlockedRolesBestEffort(ctx, env)
	syncTabTitleHerdrEvent(ctx, env)
}

func syncTabTitleHerdrEvent(ctx context.Context, env Env) {
	client := herdr.Client{Runner: env.Runner}
	panes, err := client.PaneList(ctx, "")
	if err != nil {
		return
	}
	stateRoot, stateErr := xdg.StateDir(env.Getenv)
	tracked := map[string]trackedTabTitle{}
	if stateErr == nil {
		if d, f := loadDeployment(env); f == nil {
			_ = store.Read(ctx, d.root, func(s *store.Snapshot) error {
				roles, rerr := s.Roles()
				if rerr != nil {
					return rerr
				}
				for _, r := range roles {
					if r.PaneID == "" ||
						(r.State != store.RoleActive && r.State != store.RoleCollected && r.State != store.RoleClosed) {
						continue
					}
					if old, ok := tracked[r.PaneID]; ok && (old.record.State == store.RoleActive || old.record.State == store.RoleCollected && r.State == store.RoleClosed) {
						continue
					}
					rt, terr := s.Turn(r.Role)
					tracked[r.PaneID] = trackedTabTitle{record: r, apiError: terr == nil && rt.APIError, session: rt.Session}
				}
				return nil
			})
		}
	}
	for _, pane := range panes {
		if pane.TabID == "" || pane.PaneID == "" {
			continue
		}
		sessionID := ""
		if pane.AgentSession != nil {
			sessionID = pane.AgentSession.Value
		}
		cacheFile := ""
		if sessionID != "" {
			cacheFile, err = tabTitleCachePath(env.Getenv, pane.PaneID, sessionID, true)
			if err != nil {
				continue
			}
		}
		apply := func() {
			state := tabTitleCache{}
			if cacheFile != "" {
				state = loadTabTitleCache(cacheFile, pane.PaneID)
			}
			tab, terr := client.TabGet(ctx, pane.TabID)
			if terr != nil {
				return
			}
			tier, roleName, roleTitleText := "", "", ""
			rec, isTracked := tracked[pane.PaneID]
			if isTracked {
				roleName, tier = rec.record.Role, rec.record.Tier
				roleTitleText = roleTitle(rec.record.Role, "", rec.record.Tier)
				if data, found, rerr := store.RoleTitleForPane(ctx, stateRoot, pane.PaneID); rerr == nil && found {
					roleTitleText = roleTitle(data.Role, data.AskBody, data.Tier)
				}
			}
			if pane.Tokens[consultToken] == "1" {
				tier, roleName, roleTitleText = "consult", "", strings.TrimSpace(pane.Tokens[consultTitleToken])
			}
			if !tabtitle.CanReplace(tab.Label, state.LastLabel, roleName, tier) {
				return
			}
			cachedTitle := state.LastActiveTitle
			if cachedTitle == "" {
				cachedTitle = tabtitle.UsefulTerminalTitle(tab.Label)
			}
			title := tabtitle.ResolveTitle(roleTitleText, pane.TerminalTitleStripped, cachedTitle, "", "", pane.CWD)
			status := pane.Status
			if (state.Event == "UserPromptSubmit" || state.Event == "PreInvocation") && (status == string(herdr.Idle) || status == string(herdr.Done)) {
				status = string(herdr.Working)
			}
			if rec, ok := tracked[pane.PaneID]; ok {
				if (rec.record.State == store.RoleCollected || rec.record.State == store.RoleClosed) && status != string(herdr.Working) {
					status = "gone"
				}
				if rec.apiError && rec.session == sessionID && status != string(herdr.Working) &&
					status != string(herdr.Blocked) && status != "gone" && state.Event != "UserPromptSubmit" && state.Event != "PreInvocation" {
					status = "error"
				}
			}
			previous := state.LastLabel
			if previous == "" {
				previous = tab.Label
			}
			label := tabtitle.LifecycleLabelForTier(status, previous, title, tier)
			if label == "" {
				return
			}
			if tab.Label != label {
				if client.TabRename(ctx, pane.TabID, label) != nil {
					return
				}
			}
			state.PaneID, state.SessionID, state.Event = pane.PaneID, sessionID, status
			state.LastLabel, state.LastActiveTitle = label, title
			if cacheFile != "" {
				saveTabTitleCache(cacheFile, state)
			}
		}
		if cacheFile == "" {
			apply()
		} else {
			_ = withTabTitleLock(cacheFile, func() error { apply(); return nil })
		}
	}
}

func tabTitleCachePath(getenv func(string) string, paneID, sessionID string, mkdir bool) (string, error) {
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
	sum := sha256.Sum256([]byte(paneID + "\x00" + sessionID))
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

func loadTabTitleCache(path, paneID string) tabTitleCache {
	data, err := os.ReadFile(path)
	if err != nil {
		return tabTitleCache{}
	}
	var state tabTitleCache
	if err := json.Unmarshal(data, &state); err != nil {
		return tabTitleCache{}
	}
	if state.PaneID != "" && state.PaneID != paneID {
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
