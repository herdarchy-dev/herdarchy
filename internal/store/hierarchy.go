package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Role tiers (D-1 Option A).
const (
	TierMeta   = "meta"
	TierLead   = "lead"
	TierWorker = "worker"
)

// Role lifecycle states.
const (
	RoleActive    = "active"
	RoleCollected = "collected"
	RoleClosed    = "closed"
)

// RoleRecord tracks one role in the parent-child hierarchy.
type RoleRecord struct {
	Role         string `json:"role"`
	ParentRole   string `json:"parent_role,omitempty"`
	Tier         string `json:"tier"`
	Machine      string `json:"machine"`
	PaneID       string `json:"pane_id,omitempty"`
	TabID        string `json:"tab_id,omitempty"`
	WorkspaceID  string `json:"workspace_id,omitempty"`
	WorktreePath string `json:"worktree_path,omitempty"`
	RepoRoot     string `json:"repo_root,omitempty"`
	AgentKind    string `json:"agent_kind,omitempty"`
	State        string `json:"state"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

func validAgentKind(kind string) bool {
	return kind == "" || kind == "claude" || kind == "codex" || kind == "agy"
}

// CanSpawn enforces D-1 Option A: Meta and Leads may spawn Leads or Workers;
// Workers may never spawn children. Refuses spawning reserved roles,
// duplicating active/collected roles, or introducing hierarchy cycles.
func (s *Snapshot) CanSpawn(parentRole, childRole, childTier string) error {
	if err := ValidRole(childRole); err != nil {
		return err
	}
	if childRole == Meta {
		return newError(CodeHierarchyRefused, "cannot spawn reserved role %q", Meta)
	}
	if childTier != TierLead && childTier != TierWorker {
		return newError(CodeHierarchyRefused, "spawn tier must be lead or worker, got %q", childTier)
	}
	if parentRole == "" && childTier == TierWorker {
		return newError(CodeHierarchyRefused, "worker role %q requires an active parent role", childRole)
	}
	if parentRole != "" {
		if err := ValidRole(parentRole); err != nil {
			return err
		}
		if parentRole == childRole {
			return newError(CodeHierarchyRefused, "role %q cannot spawn itself", parentRole)
		}
		if parent, ok, err := s.Role(parentRole); err != nil {
			return err
		} else if ok {
			if parent.Tier == TierWorker {
				return newError(CodeHierarchyRefused,
					"worker role %q cannot spawn children; only meta or a lead may spawn", parentRole)
			}
			if parent.State != RoleActive {
				return newError(CodeHierarchyRefused,
					"parent role %q is %s, not active", parentRole, parent.State)
			}
		}
		// Prevent hierarchy cycles: childRole must not already be an ancestor of parentRole.
		seen := map[string]bool{}
		cur := parentRole
		for cur != "" && !seen[cur] {
			seen[cur] = true
			if cur == childRole {
				return newError(CodeHierarchyRefused,
					"spawning %q under %q would create a hierarchy cycle", childRole, parentRole)
			}
			rec, ok, err := s.Role(cur)
			if err != nil {
				return err
			}
			if !ok {
				break
			}
			cur = rec.ParentRole
		}
	}
	if existing, ok, err := s.Role(childRole); err != nil {
		return err
	} else if ok {
		if existing.State != RoleClosed {
			return newError(CodeHierarchyRefused,
				"role %q is still %s; close/clean it up before re-spawning", childRole, existing.State)
		}
		kids, err := s.ActiveChildren(childRole)
		if err != nil {
			return err
		}
		if len(kids) > 0 {
			return newError(CodeHierarchyRefused,
				"role %q still has active child role(s): %s", childRole, strings.Join(kids, ", "))
		}
	}
	return nil
}

// RegisterRole records a spawned role in the hierarchy after enforcing D-1 Option A.
func (tx *Tx) RegisterRole(rec RoleRecord) (RoleRecord, error) {
	if err := tx.CanSpawn(rec.ParentRole, rec.Role, rec.Tier); err != nil {
		return RoleRecord{}, err
	}
	if !validAgentKind(rec.AgentKind) {
		return RoleRecord{}, newError(CodeHierarchyRefused, "unsupported agent kind %q", rec.AgentKind)
	}
	ts := tx.now.UTC().Format(time.RFC3339Nano)
	machine := strings.TrimSpace(rec.Machine)
	if machine == "" {
		machine = "local"
	}
	// Auto-seed an untracked parent (meta or human-started lead) so the FK holds.
	if rec.ParentRole != "" {
		if _, ok, err := tx.Role(rec.ParentRole); err != nil {
			return RoleRecord{}, err
		} else if !ok {
			pTier := TierLead
			if rec.ParentRole == Meta {
				pTier = TierMeta
			}
			_, err := tx.tx.ExecContext(tx.ctx,
				`INSERT INTO roles (role, parent_role, tier, machine, state, created_at, updated_at)
				 VALUES (?, NULL, ?, 'local', ?, ?, ?)`,
				rec.ParentRole, pTier, RoleActive, ts, ts,
			)
			if err != nil {
				return RoleRecord{}, classify(err)
			}
		}
	}

	var parentVal any
	if rec.ParentRole != "" {
		parentVal = rec.ParentRole
	}
	_, err := tx.tx.ExecContext(tx.ctx,
		`INSERT INTO roles (
			role, parent_role, tier, machine, pane_id, tab_id, workspace_id,
			worktree_path, repo_root, agent_kind, state, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(role) DO UPDATE SET
			parent_role = excluded.parent_role,
			tier = excluded.tier,
			machine = excluded.machine,
			pane_id = excluded.pane_id,
			tab_id = excluded.tab_id,
			workspace_id = excluded.workspace_id,
			worktree_path = excluded.worktree_path,
			repo_root = excluded.repo_root,
			agent_kind = excluded.agent_kind,
			state = excluded.state,
			created_at = excluded.created_at,
			updated_at = excluded.updated_at`,
		rec.Role, parentVal, rec.Tier, machine,
		rec.PaneID, rec.TabID, rec.WorkspaceID,
		rec.WorktreePath, rec.RepoRoot, rec.AgentKind,
		RoleActive, ts, ts,
	)
	if err != nil {
		return RoleRecord{}, classify(err)
	}
	saved, _, err := tx.Role(rec.Role)
	return saved, err
}

// Role returns the tracked RoleRecord for name, or ok=false if absent.
func (s *Snapshot) Role(name string) (RoleRecord, bool, error) {
	var r RoleRecord
	var parent sql.NullString
	err := s.tx.QueryRowContext(s.ctx,
		`SELECT role, parent_role, tier, machine, pane_id, tab_id, workspace_id,
		        worktree_path, repo_root, agent_kind, state, created_at, updated_at
		 FROM roles WHERE role = ?`,
		name,
	).Scan(
		&r.Role, &parent, &r.Tier, &r.Machine, &r.PaneID, &r.TabID, &r.WorkspaceID,
		&r.WorktreePath, &r.RepoRoot, &r.AgentKind, &r.State, &r.CreatedAt, &r.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return RoleRecord{}, false, nil
	}
	if err != nil {
		return RoleRecord{}, false, classify(err)
	}
	r.ParentRole = parent.String
	return r, true, nil
}

// Roles returns all tracked roles ordered by created_at then role name.
func (s *Snapshot) Roles() ([]RoleRecord, error) {
	rows, err := s.tx.QueryContext(s.ctx,
		`SELECT role, parent_role, tier, machine, pane_id, tab_id, workspace_id,
		        worktree_path, repo_root, agent_kind, state, created_at, updated_at
		 FROM roles ORDER BY created_at, role`,
	)
	if err != nil {
		return nil, classify(err)
	}
	defer rows.Close()
	var out []RoleRecord
	for rows.Next() {
		var r RoleRecord
		var parent sql.NullString
		if err := rows.Scan(
			&r.Role, &parent, &r.Tier, &r.Machine, &r.PaneID, &r.TabID, &r.WorkspaceID,
			&r.WorktreePath, &r.RepoRoot, &r.AgentKind, &r.State, &r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return nil, classify(err)
		}
		r.ParentRole = parent.String
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, classify(err)
	}
	return out, nil
}

// ActiveChildren returns active child role names of parent.
func (s *Snapshot) ActiveChildren(parent string) ([]string, error) {
	rows, err := s.tx.QueryContext(s.ctx,
		`SELECT role FROM roles WHERE parent_role = ? AND state = ? ORDER BY role`,
		parent, RoleActive,
	)
	if err != nil {
		return nil, classify(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, classify(err)
		}
		out = append(out, name)
	}
	if err := rows.Err(); err != nil {
		return nil, classify(err)
	}
	return out, nil
}

// OpenAsksCount returns the number of open asks/forwards addressed to role.
func (s *Snapshot) OpenAsksCount(role string) (int, error) {
	var n int
	err := s.tx.QueryRowContext(s.ctx,
		`SELECT count(*) FROM messages
		 WHERE recipient = ? AND state IN ('sent', 'delivered') AND kind IN ('ask', 'forward')`,
		role,
	).Scan(&n)
	if err != nil {
		return 0, classify(err)
	}
	return n, nil
}

// CollectRole transitions name to collected (or closed when markClosed is true).
// Meta can never be collected. Unless force is true, it refuses if name has
// active children or open asks.
func (tx *Tx) CollectRole(name string, markClosed, force bool) (RoleRecord, error) {
	if name == Meta {
		return RoleRecord{}, newError(CodeHierarchyRefused, "cannot collect reserved role %q", Meta)
	}
	rec, ok, err := tx.Role(name)
	if err != nil {
		return RoleRecord{}, err
	}
	if !ok {
		return RoleRecord{}, newError(CodeRoleNotFound, "role %q is not tracked in the store", name)
	}
	if rec.Tier == TierMeta {
		return RoleRecord{}, newError(CodeHierarchyRefused, "cannot collect meta role %q", name)
	}
	if !force {
		children, err := tx.ActiveChildren(name)
		if err != nil {
			return RoleRecord{}, err
		}
		if len(children) > 0 {
			return RoleRecord{}, newError(CodeRoleNotCollectable,
				"role %q still has active child role(s): %s", name, strings.Join(children, ", "))
		}
		openAsks, err := tx.OpenAsksCount(name)
		if err != nil {
			return RoleRecord{}, err
		}
		if openAsks > 0 {
			return RoleRecord{}, newError(CodeRoleNotCollectable,
				"role %q still has %d open ask(s)", name, openAsks)
		}
	}
	nextState := RoleCollected
	if markClosed {
		nextState = RoleClosed
	}
	ts := tx.now.UTC().Format(time.RFC3339Nano)
	if _, err := tx.tx.ExecContext(tx.ctx,
		`UPDATE roles SET state = ?, updated_at = ? WHERE role = ?`,
		nextState, ts, name,
	); err != nil {
		return RoleRecord{}, classify(err)
	}
	rec.State = nextState
	rec.UpdatedAt = ts
	return rec, nil
}

// RebindRolePane updates the active pane/tab/workspace/kind of a role (used by handoff commit).
func (tx *Tx) RebindRolePane(name, paneID, tabID, workspaceID, agentKind string) error {
	if err := ValidRole(name); err != nil {
		return err
	}
	if !validAgentKind(agentKind) {
		return newError(CodeHandoffInvalid, "unsupported agent kind %q", agentKind)
	}
	ts := tx.now.UTC().Format(time.RFC3339Nano)
	res, err := tx.tx.ExecContext(tx.ctx,
		`UPDATE roles SET pane_id = ?, tab_id = ?, workspace_id = ?, agent_kind = ?, state = ?, updated_at = ? WHERE role = ?`,
		paneID, tabID, workspaceID, agentKind, RoleActive, ts, name,
	)
	if err != nil {
		return classify(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		tier := TierLead
		if name == Meta {
			tier = TierMeta
		}
		_, err = tx.tx.ExecContext(tx.ctx,
			`INSERT INTO roles (role, parent_role, tier, machine, pane_id, tab_id, workspace_id, agent_kind, state, created_at, updated_at)
			 VALUES (?, NULL, ?, 'local', ?, ?, ?, ?, ?, ?, ?)`,
			name, tier, paneID, tabID, workspaceID, agentKind, RoleActive, ts, ts,
		)
		if err != nil {
			return classify(err)
		}
	}
	return nil
}
