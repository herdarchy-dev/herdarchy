package cli

import (
	"context"
	"encoding/json"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/actor"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/tabtitle"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

type tabTitleHookPayload struct {
	HookEventName    string `json:"hook_event_name"`
	SessionID        string `json:"session_id"`
	AgentID          string `json:"agent_id"`
	InvocationNum    int    `json:"invocationNum"`
	ConversationID   string `json:"conversationId"`
	AgyHookEventName string `json:"hookEventName"`
	ToolName         string `json:"tool_name"`
	// Antigravity nests the tool name in both PreToolUse and PostToolUse.
	ToolCall struct {
		Name string `json:"name"`
	} `json:"toolCall"`
}

// isQuestionTool reports whether name is a host tool that waits for the user
// to answer: Antigravity, Claude Code, and Codex in that order.
func isQuestionTool(name string) bool {
	return name == "ask_question" || name == "AskUserQuestion" || name == "request_user_input"
}

func newRoleTabTitleCmd(env Env) *cobra.Command {
	var herdrEvent bool
	cmd := &cobra.Command{
		Use:   "tab-title",
		Short: "Update managed Herdr tab labels from hook stdin or lifecycle events",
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
	cmd.Flags().BoolVar(&herdrEvent, "herdr-event", false, "sync labels from current Herdr pane state")
	return markInternal(cmd)
}

func runTabTitleHook(ctx context.Context, env Env) {
	if env.Getenv == nil || env.Getenv("HERDR_ENV") != "1" || env.Getenv("HERDARCHY_REVIEW") == "1" || env.Stdin == nil {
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
	if payload.ToolName == "" {
		payload.ToolName = payload.ToolCall.Name
	}
	identity, identityErr := actor.Resolve(actor.ResolveInput{HookAgentID: payload.AgentID, HookSessionID: payload.SessionID})
	if identityErr != nil || actorIsSubagent(identity) || payload.SessionID == "" {
		return
	}
	if payload.HookEventName == "PreInvocation" && payload.InvocationNum > 0 {
		return
	}
	event := payload.HookEventName
	if (event == "PreToolUse" || event == "PostToolUse") && isQuestionTool(payload.ToolName) {
		// The hook's own pane is authoritative; session IDs can be attributed
		// to another pane.
		setQuestionWaiting(ctx, env, env.Getenv("HERDR_PANE_ID"), event == "PreToolUse")
		return
	}
	switch payload.HookEventName {
	case "UserPromptSubmit", "PreInvocation", "PostToolUse", "Stop", "StopFailure":
	default:
		return
	}
	pane, err := (herdr.Client{Runner: env.Runner}).PaneCurrent(ctx)
	if err != nil || pane.AgentSession == nil || pane.AgentSession.Value == "" {
		return
	}
	live := herdr.Agent{PaneID: pane.PaneID, AgentSession: pane.AgentSession}
	identity, identityErr = actor.Resolve(actor.ResolveInput{
		PaneID: pane.PaneID, HookAgentID: payload.AgentID, HookSessionID: payload.SessionID,
		Agents: []herdr.Agent{live},
	})
	if identityErr != nil || actorIsSubagent(identity) {
		return
	}
	syncPaneTabTitle(ctx, env, pane.PaneID)
}

// setQuestionWaiting sets or clears the question mark of paneID and repaints
// its tab. It does nothing when the mark already has the wanted state.
func setQuestionWaiting(ctx context.Context, env Env, paneID string, waiting bool) {
	if paneID == "" {
		return
	}
	client := herdr.Client{Runner: env.Runner}
	panes, err := client.PaneList(ctx, "")
	if err != nil {
		return
	}
	for _, pane := range panes {
		if pane.PaneID != paneID {
			continue
		}
		if (pane.Tokens[questionToken] == "1") == waiting {
			return
		}
		value := ""
		if waiting {
			value = "1"
		}
		if client.PaneReportMetadata(ctx, paneID, questionToken, value) == nil {
			syncPaneTabTitle(ctx, env, paneID)
		}
		return
	}
}

func runTabTitleHerdrEvent(ctx context.Context, env Env) {
	notifyBlockedRolesBestEffort(ctx, env)
	syncAllManagedTabTitles(ctx, env)
}

func syncPaneTabTitle(ctx context.Context, env Env, paneID string) {
	if paneID == "" {
		return
	}
	client := herdr.Client{Runner: env.Runner}
	panes, err := client.PaneList(ctx, "")
	if err != nil {
		return
	}
	for _, pane := range panes {
		if pane.PaneID == paneID {
			syncPaneTitleFromState(ctx, env, client, pane)
			return
		}
	}
}

func syncAllManagedTabTitles(ctx context.Context, env Env) {
	client := herdr.Client{Runner: env.Runner}
	panes, err := client.PaneList(ctx, "")
	if err != nil {
		return
	}
	for _, pane := range panes {
		syncPaneTitleFromState(ctx, env, client, pane)
	}
}

func clearConsultTabTitle(ctx context.Context, client herdr.Client, paneID string) {
	panes, err := client.PaneList(ctx, "")
	if err != nil {
		return
	}
	for _, pane := range panes {
		if pane.PaneID != paneID || pane.TabID == "" {
			continue
		}
		tab, err := client.TabGet(ctx, pane.TabID)
		if err == nil && strings.HasPrefix(tab.Label, "💬 ") {
			_ = client.TabRename(ctx, pane.TabID, strings.TrimPrefix(tab.Label, "💬 "))
		}
		return
	}
}

func syncPaneTitleFromState(ctx context.Context, env Env, client herdr.Client, pane herdr.Pane) {
	if pane.PaneID == "" || pane.TabID == "" {
		return
	}
	in, ok := tabTitleInput(ctx, env, pane)
	if !ok {
		return
	}
	label, managed := tabtitle.Project(in)
	if !managed {
		return
	}
	renameTabTitleIfNeeded(ctx, client, pane.TabID, label)
}

func renameTabTitleIfNeeded(ctx context.Context, client herdr.Client, tabID, label string) {
	if tabID == "" || label == "" {
		return
	}
	tab, err := client.TabGet(ctx, tabID)
	if err != nil || tab.Label == label {
		return
	}
	_ = client.TabRename(ctx, tabID, label)
}

func tabTitleInput(ctx context.Context, env Env, pane herdr.Pane) (tabtitle.Input, bool) {
	in := tabtitle.Input{
		AgentStatus:     pane.Status,
		QuestionWaiting: pane.Tokens[questionToken] == "1",
	}
	if pane.Tokens[consultToken] == "1" {
		in.Consult = true
		in.ConsultTitle = pane.Tokens[consultTitleToken]
		in.CWD = pane.CWD
		return in, true
	}
	if env.Getenv == nil {
		return tabtitle.Input{}, false
	}
	root, err := xdg.StateDir(env.Getenv)
	if err != nil {
		return tabtitle.Input{}, false
	}
	role, found, err := store.RoleTitleForPane(ctx, root, pane.PaneID)
	if err != nil || !found {
		return tabtitle.Input{}, false
	}
	in.Role, in.Tier = role.Role, role.Tier
	if pane.AgentSession == nil || pane.AgentSession.Value == "" {
		return in, true
	}
	_ = store.Read(ctx, root, func(snapshot *store.Snapshot) error {
		turn, err := snapshot.Turn(role.Role)
		if err != nil || turn.Session == "" || turn.Session != pane.AgentSession.Value {
			return err
		}
		in.TurnBusy = turn.Turn == store.TurnBusy
		in.APIError = turn.APIError
		return nil
	})
	return in, true
}
