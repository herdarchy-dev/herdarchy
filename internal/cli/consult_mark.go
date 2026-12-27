package cli

import "github.com/herdarchy-dev/herdarchy/internal/herdr"

const consultToken = "herdarchy-consult"
const consultTitleToken = "herdarchy-consult-title"

// questionToken marks a pane whose agent waits on a user-question tool.
const questionToken = "herdarchy-question"

type consultPaneIndex struct {
	panes      map[string]bool
	tabs       map[string]bool
	workspaces map[string]bool
	roles      map[string]bool
}

func indexConsultPanes(agents []herdr.Agent, panes []herdr.Pane) consultPaneIndex {
	i := consultPaneIndex{
		panes:      map[string]bool{},
		tabs:       map[string]bool{},
		workspaces: map[string]bool{},
		roles:      map[string]bool{},
	}
	for _, a := range agents {
		if a.Tokens[consultToken] == "1" {
			i.add(a.PaneID, a.TabID, a.WorkspaceID, a.Name)
		}
	}
	for _, p := range panes {
		if p.Tokens[consultToken] == "1" {
			i.add(p.PaneID, p.TabID, p.WorkspaceID, "")
		}
	}
	for _, a := range agents {
		if i.panes[a.PaneID] && a.Name != "" {
			i.roles[a.Name] = true
		}
	}
	return i
}

func (i consultPaneIndex) add(paneID, tabID, workspaceID, role string) {
	if paneID != "" {
		i.panes[paneID] = true
	}
	if tabID != "" {
		i.tabs[tabID] = true
	}
	if workspaceID != "" {
		i.workspaces[workspaceID] = true
	}
	if role != "" {
		i.roles[role] = true
	}
}

func (i consultPaneIndex) marksRole(role, paneID string) bool {
	return i.roles[role] || i.panes[paneID]
}

func (i consultPaneIndex) protectsCleanup(paneID, tabID, role string) bool {
	return i.marksRole(role, paneID) || i.tabs[tabID]
}

func (i consultPaneIndex) protectsWorkspace(workspaceID string) bool {
	return workspaceID != "" && i.workspaces[workspaceID]
}

func filterConsultAgents(agents []herdr.Agent, index consultPaneIndex) []herdr.Agent {
	filtered := make([]herdr.Agent, 0, len(agents))
	for _, agent := range agents {
		if index.panes[agent.PaneID] {
			continue
		}
		filtered = append(filtered, agent)
	}
	return filtered
}
