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
	Project      string `json:"project,omitempty"`
	AgentKind    string `json:"agent_kind,omitempty"`
	State        string `json:"state"`
	PausedUntil  string `json:"paused_until,omitempty"`
	PauseReason  string `json:"pause_reason,omitempty"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
	Workflow     string `json:"workflow,omitempty"`
	MaxRework    int    `json:"max_rework,omitempty"`
	SpawnProfile string `json:"spawn_profile,omitempty"`
}

// IsPausedAt reports whether r has a valid future pause deadline at now.
func (r RoleRecord) IsPausedAt(now time.Time) bool {
	if r.PausedUntil == "" {
		return false
	}
	until, err := time.Parse(time.RFC3339Nano, r.PausedUntil)
	return err == nil && now.Before(until)
}

func validAgentKind(kind string) bool {
	return kind == "" || kind == "claude" || kind == "codex" || kind == "agy"
}

func (s *Snapshot) validateParentAndNoCycle(parentRole, childRole string) error {
	if parentRole == "" {
		return nil
	}
	if err := ValidRole(parentRole); err != nil {
		return err
	}
	var alias bool
	if err := s.tx.QueryRowContext(s.ctx, `SELECT EXISTS(SELECT 1 FROM role_renames WHERE old_role=? AND state IN ('applying','applied'))`, parentRole).Scan(&alias); err != nil {
		return classify(err)
	}
	if alias {
		return newError(CodeHierarchyRefused, "parent role %q is reserved by an alias", parentRole)
	}
	if parentRole == childRole {
		return newError(CodeHierarchyRefused, "role %q cannot be its own parent", parentRole)
	}
	if parent, ok, err := s.Role(parentRole); err != nil {
		return err
	} else if ok {
		if parent.Tier == TierWorker {
			return newError(CodeHierarchyRefused,
				"worker role %q cannot have children; only meta or a lead may be a parent", parentRole)
		}
		if parent.State != RoleActive {
			return newError(CodeHierarchyRefused,
				"parent role %q is %s, not active", parentRole, parent.State)
		}
	}
	seen := map[string]bool{}
	cur := parentRole
	for cur != "" && !seen[cur] {
		seen[cur] = true
		if cur == childRole {
			return newError(CodeHierarchyRefused,
				"placing %q under %q would create a hierarchy cycle", childRole, parentRole)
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
	return nil
}

func (tx *Tx) ensureParentSeed(parentRole, ts string) error {
	if parentRole == "" {
		return nil
	}
	if _, ok, err := tx.Role(parentRole); err != nil {
		return err
	} else if !ok {
		pTier := TierLead
		if parentRole == Meta {
			pTier = TierMeta
		}
		_, err := tx.tx.ExecContext(tx.ctx,
			`INSERT INTO roles (role, parent_role, tier, machine, state, created_at, updated_at)
			 VALUES (?, NULL, ?, 'local', ?, ?, ?)`,
			parentRole, pTier, RoleActive, ts, ts,
		)
		if err != nil {
			return classify(err)
		}
	}
	return nil
}

// CanSpawn enforces D-1 Option A: Meta and Leads may spawn Leads or Workers;
// Workers may never spawn children. Refuses spawning reserved roles,
// duplicating active roles, or introducing hierarchy cycles.
func (s *Snapshot) CanSpawn(parentRole, childRole, childTier string) error {
	if err := ValidRole(childRole); err != nil {
		return err
	}
	if childRole == Meta {
		return newError(CodeHierarchyRefused, "cannot spawn reserved role %q", Meta)
	}
	var alias bool
	if err := s.tx.QueryRowContext(s.ctx, `SELECT EXISTS(SELECT 1 FROM role_renames WHERE old_role=? AND state IN ('applying','applied'))`, childRole).Scan(&alias); err != nil {
		return classify(err)
	}
	if alias {
		return newError(CodeHierarchyRefused, "role %q is reserved by an alias", childRole)
	}
	if _, open, err := s.OpenHandoffForRole(childRole); err != nil {
		return err
	} else if open {
		return newError(CodeHierarchyRefused, "role %q has an open handoff", childRole)
	}
	if childTier != TierLead && childTier != TierWorker {
		return newError(CodeHierarchyRefused, "spawn tier must be lead or worker, got %q", childTier)
	}
	if parentRole == "" && childTier == TierWorker {
		return newError(CodeHierarchyRefused, "worker role %q requires an active parent role", childRole)
	}
	if err := s.validateParentAndNoCycle(parentRole, childRole); err != nil {
		return err
	}
	if existing, ok, err := s.Role(childRole); err != nil {
		return err
	} else if ok {
		if existing.State != RoleClosed && existing.State != RoleCollected {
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
	if err := tx.ensureParentSeed(rec.ParentRole, ts); err != nil {
		return RoleRecord{}, err
	}

	var parentVal any
	if rec.ParentRole != "" {
		parentVal = rec.ParentRole
	}
	_, err := tx.tx.ExecContext(tx.ctx,
		`INSERT INTO roles (
			role, parent_role, tier, machine, pane_id, tab_id, workspace_id,
			worktree_path, repo_root, project, agent_kind, state, created_at, updated_at, workflow, max_rework, spawn_profile
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(role) DO UPDATE SET
			parent_role = excluded.parent_role,
			tier = excluded.tier,
			machine = excluded.machine,
			pane_id = excluded.pane_id,
			tab_id = excluded.tab_id,
			workspace_id = excluded.workspace_id,
			worktree_path = excluded.worktree_path,
			repo_root = excluded.repo_root,
			project = excluded.project,
			agent_kind = excluded.agent_kind,
			state = excluded.state,
			paused_until = NULL, pause_reason = '',
			created_at = excluded.created_at,
			workflow = excluded.workflow, max_rework = excluded.max_rework, spawn_profile = excluded.spawn_profile,
			updated_at = excluded.updated_at`,
		rec.Role, parentVal, rec.Tier, machine,
		rec.PaneID, rec.TabID, rec.WorkspaceID,
		rec.WorktreePath, rec.RepoRoot, rec.Project, rec.AgentKind,
		RoleActive, ts, ts, rec.Workflow, rec.MaxRework, rec.SpawnProfile,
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
	var parent, pausedUntil sql.NullString
	err := s.tx.QueryRowContext(s.ctx,
		`SELECT role, parent_role, tier, machine, pane_id, tab_id, workspace_id,
		        worktree_path, repo_root, project, agent_kind, state, paused_until, pause_reason, created_at, updated_at, workflow, max_rework, spawn_profile
		 FROM roles WHERE role = ?`,
		name,
	).Scan(
		&r.Role, &parent, &r.Tier, &r.Machine, &r.PaneID, &r.TabID, &r.WorkspaceID,
		&r.WorktreePath, &r.RepoRoot, &r.Project, &r.AgentKind, &r.State, &pausedUntil, &r.PauseReason, &r.CreatedAt, &r.UpdatedAt, &r.Workflow, &r.MaxRework, &r.SpawnProfile,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return RoleRecord{}, false, nil
	}
	if err != nil {
		return RoleRecord{}, false, classify(err)
	}
	r.ParentRole, r.PausedUntil = parent.String, pausedUntil.String
	return r, true, nil
}

// Roles returns all tracked roles ordered by created_at then role name.
func (s *Snapshot) Roles() ([]RoleRecord, error) {
	rows, err := s.tx.QueryContext(s.ctx,
		`SELECT role, parent_role, tier, machine, pane_id, tab_id, workspace_id,
		        worktree_path, repo_root, project, agent_kind, state, paused_until, pause_reason, created_at, updated_at, workflow, max_rework, spawn_profile
		 FROM roles ORDER BY created_at, role`,
	)
	if err != nil {
		return nil, classify(err)
	}
	defer rows.Close()
	var out []RoleRecord
	for rows.Next() {
		var r RoleRecord
		var parent, pausedUntil sql.NullString
		if err := rows.Scan(
			&r.Role, &parent, &r.Tier, &r.Machine, &r.PaneID, &r.TabID, &r.WorkspaceID,
			&r.WorktreePath, &r.RepoRoot, &r.Project, &r.AgentKind, &r.State, &pausedUntil, &r.PauseReason, &r.CreatedAt, &r.UpdatedAt, &r.Workflow, &r.MaxRework, &r.SpawnProfile,
		); err != nil {
			return nil, classify(err)
		}
		r.ParentRole, r.PausedUntil = parent.String, pausedUntil.String
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, classify(err)
	}
	return out, nil
}

// RoleByPane returns the active tracked role currently assigned to paneID.
func (s *Snapshot) RoleByPane(paneID string) (RoleRecord, bool, error) {
	var name string
	err := s.tx.QueryRowContext(s.ctx, `SELECT role FROM roles WHERE state = ? AND pane_id = ? ORDER BY updated_at DESC LIMIT 1`, RoleActive, paneID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return RoleRecord{}, false, nil
	}
	if err != nil {
		return RoleRecord{}, false, classify(err)
	}
	return s.Role(name)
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
		 WHERE recipient = ? AND `+unsettledMessageStatePredicate("state")+` AND kind IN ('ask', 'forward')`,
		role,
	).Scan(&n)
	if err != nil {
		return 0, classify(err)
	}
	return n, nil
}

// HasReceivedMessage reports whether role has ever been the recipient of any
// stored message (ask, forward, note, or reply).
func (s *Snapshot) HasReceivedMessage(role string) (bool, error) {
	var exists bool
	err := s.tx.QueryRowContext(s.ctx,
		`SELECT EXISTS(SELECT 1 FROM messages WHERE recipient = ?)`,
		role,
	).Scan(&exists)
	if err != nil {
		return false, classify(err)
	}
	return exists, nil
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
		`UPDATE roles SET state = ?, paused_until = NULL, pause_reason = '', updated_at = ? WHERE role = ?`,
		nextState, ts, name,
	); err != nil {
		return RoleRecord{}, classify(err)
	}
	rec.State, rec.PausedUntil, rec.PauseReason, rec.UpdatedAt = nextState, "", "", ts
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
		var alias bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM role_renames WHERE old_role=? AND state IN ('applying','applied'))`, name).Scan(&alias); err != nil {
			return classify(err)
		}
		if alias {
			return newError(CodeHierarchyRefused, "role %q is reserved by an alias", name)
		}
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

// CanAdopt checks whether adopting rec would be accepted by AdoptRole without
// modifying the store. Callers can invoke this before mutating external herdr
// state (such as renaming an unnamed pane).
func (s *Snapshot) CanAdopt(rec RoleRecord) error {
	if err := ValidRole(rec.Role); err != nil {
		return err
	}
	if strings.TrimSpace(rec.PaneID) == "" {
		return newError(CodeHierarchyRefused, "adopt requires a non-empty pane_id for role %q", rec.Role)
	}
	if !validAgentKind(rec.AgentKind) {
		return newError(CodeHierarchyRefused, "unsupported agent kind %q", rec.AgentKind)
	}
	if rec.Role == Meta {
		if rec.Tier != "" && rec.Tier != TierMeta {
			return newError(CodeHierarchyRefused, "reserved role %q must use tier %q, got %q", Meta, TierMeta, rec.Tier)
		}
		if rec.ParentRole != "" {
			return newError(CodeHierarchyRefused, "reserved role %q cannot have a parent role", Meta)
		}
		rec.Tier = TierMeta
	} else {
		if rec.Tier != TierLead && rec.Tier != TierWorker {
			return newError(CodeHierarchyRefused, "adopt tier for %q must be lead or worker, got %q", rec.Role, rec.Tier)
		}
		if rec.Tier == TierWorker && rec.ParentRole == "" {
			return newError(CodeHierarchyRefused, "worker role %q requires --parent", rec.Role)
		}
	}
	var owner string
	err := s.tx.QueryRowContext(s.ctx,
		`SELECT role FROM roles WHERE pane_id = ? AND state = ? AND role != ? LIMIT 1`,
		rec.PaneID, RoleActive, rec.Role,
	).Scan(&owner)
	if err == nil {
		return newError(CodeHierarchyRefused, "pane %s is already owned by unclosed role %q", rec.PaneID, owner)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return classify(err)
	}
	existing, exists, err := s.Role(rec.Role)
	if err != nil {
		return err
	}
	if exists && existing.State == RoleActive {
		if existing.PaneID == rec.PaneID {
			if rec.Tier != existing.Tier {
				return newError(CodeHierarchyRefused,
					"role %q is already active on pane %s with tier %q, cannot re-adopt as %q",
					rec.Role, rec.PaneID, existing.Tier, rec.Tier)
			}
			if rec.ParentRole != existing.ParentRole {
				return newError(CodeHierarchyRefused,
					"role %q is already active on pane %s with parent %q, cannot re-adopt with parent %q",
					rec.Role, rec.PaneID, existing.ParentRole, rec.ParentRole)
			}
			return nil
		}
		if existing.State == RoleActive && existing.PaneID == "" {
			// Binding an auto-seeded unbound stub (meta or parent lead).
			if rec.Role != Meta {
				if rec.Tier == TierWorker {
					kids, kerr := s.ActiveChildren(rec.Role)
					if kerr != nil {
						return kerr
					}
					if len(kids) > 0 {
						return newError(CodeHierarchyRefused,
							"role %q has active child role(s) (%s) and cannot be adopted as worker",
							rec.Role, strings.Join(kids, ", "))
					}
				}
				if err := s.validateParentAndNoCycle(rec.ParentRole, rec.Role); err != nil {
					return err
				}
			}
			return nil
		}
		return newError(CodeHierarchyRefused,
			"role %q is already %s (pane=%q); use handoff or collect before adopting a different pane",
			rec.Role, existing.State, existing.PaneID)
	}
	if rec.Role != Meta {
		return s.CanSpawn(rec.ParentRole, rec.Role, rec.Tier)
	}
	return nil
}

// AdoptRole registers an already-running herdr agent (such as a manually
// started root orchestrator, meta, or pre-existing worker) in the roles table.
// Re-adopting the same role on the same pane is idempotent and refreshes its
// tab/workspace/repo metadata; adopting a role that is already active on a
// different pane or adopting a pane owned by another active role is refused.
func (tx *Tx) AdoptRole(rec RoleRecord) (RoleRecord, error) {
	if err := tx.CanAdopt(rec); err != nil {
		return RoleRecord{}, err
	}
	if rec.Role == Meta {
		rec.Tier = TierMeta
	}

	existing, exists, err := tx.Role(rec.Role)
	if err != nil {
		return RoleRecord{}, err
	}
	if exists && existing.State == RoleActive && existing.PaneID == rec.PaneID {
		// Idempotent refresh for the same live role/pane.
		ts := tx.now.UTC().Format(time.RFC3339Nano)
		machine := strings.TrimSpace(rec.Machine)
		if machine == "" {
			machine = existing.Machine
			if machine == "" {
				machine = "local"
			}
		}
		worktreePath := existing.WorktreePath
		if rec.WorktreePath != "" {
			worktreePath = rec.WorktreePath
		}
		repoRoot := existing.RepoRoot
		if rec.RepoRoot != "" {
			repoRoot = rec.RepoRoot
		}
		project := existing.Project
		if rec.Project != "" {
			project = rec.Project
		}
		agentKind := existing.AgentKind
		if rec.AgentKind != "" {
			agentKind = rec.AgentKind
		}
		if _, err := tx.tx.ExecContext(tx.ctx,
			`UPDATE roles SET machine = ?, tab_id = ?, workspace_id = ?, worktree_path = ?, repo_root = ?, project = ?, agent_kind = ?, updated_at = ? WHERE role = ?`,
			machine, rec.TabID, rec.WorkspaceID, worktreePath, repoRoot, project, agentKind, ts, rec.Role,
		); err != nil {
			return RoleRecord{}, classify(err)
		}
		saved, _, err := tx.Role(rec.Role)
		return saved, err
	}

	ts := tx.now.UTC().Format(time.RFC3339Nano)
	machine := strings.TrimSpace(rec.Machine)
	if machine == "" {
		machine = "local"
	}
	if err := tx.ensureParentSeed(rec.ParentRole, ts); err != nil {
		return RoleRecord{}, err
	}

	var parentVal any
	if rec.ParentRole != "" {
		parentVal = rec.ParentRole
	}
	if _, err := tx.tx.ExecContext(tx.ctx,
		`INSERT INTO roles (
			role, parent_role, tier, machine, pane_id, tab_id, workspace_id,
			worktree_path, repo_root, project, agent_kind, state, created_at, updated_at, workflow, max_rework
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(role) DO UPDATE SET
			parent_role = excluded.parent_role,
			tier = excluded.tier,
			machine = excluded.machine,
			pane_id = excluded.pane_id,
			tab_id = excluded.tab_id,
			workspace_id = excluded.workspace_id,
			worktree_path = excluded.worktree_path,
			repo_root = excluded.repo_root,
			project = excluded.project,
			agent_kind = excluded.agent_kind,
			state = excluded.state,
			paused_until = NULL,
			pause_reason = '',
			created_at = CASE WHEN excluded.tier = 'lead' THEN excluded.created_at ELSE roles.created_at END,
			workflow = excluded.workflow, max_rework = excluded.max_rework, spawn_profile = '',
			updated_at = excluded.updated_at`,
		rec.Role, parentVal, rec.Tier, machine,
		rec.PaneID, rec.TabID, rec.WorkspaceID,
		rec.WorktreePath, rec.RepoRoot, rec.Project, rec.AgentKind,
		RoleActive, ts, ts, rec.Workflow, rec.MaxRework,
	); err != nil {
		return RoleRecord{}, classify(err)
	}
	saved, _, err := tx.Role(rec.Role)
	return saved, err
}

// ValidateRoleParent checks tier, active-parent, and cycle rules for reparenting roleName.
func (s *Snapshot) ValidateRoleParent(roleName, parentRole string) error {
	rec, ok, err := s.Role(roleName)
	if err != nil {
		return err
	}
	if !ok || rec.State != RoleActive {
		return newError(CodeRoleNotFound, "active role %q not found", roleName)
	}
	if rec.Tier == TierMeta || rec.Role == Meta || strings.TrimSpace(parentRole) == "" {
		return newError(CodeHierarchyRefused, "cannot set parent %q on role %q (%s)", parentRole, rec.Role, rec.Tier)
	}
	if err := s.validateParentAndNoCycle(parentRole, rec.Role); err != nil {
		return err
	}
	parent, ok, err := s.Role(parentRole)
	if err != nil {
		return err
	}
	if !ok {
		if rec.Tier == TierLead && parentRole == Meta {
			return nil
		}
		return newError(CodeHierarchyRefused, "active parent role %q not found", parentRole)
	}
	if rec.Tier == TierLead && parent.Tier != TierMeta {
		return newError(CodeHierarchyRefused, "lead role %q must have parent %q, got %q (%s)", rec.Role, Meta, parent.Role, parent.Tier)
	}
	return nil
}

// MoveRole atomically updates an active role's pane/workspace/tab placement and/or parent_role.
func (tx *Tx) MoveRole(roleName, paneID, workspaceID, tabID, parentRole string) (RoleRecord, error) {
	if parentRole != "" {
		if err := tx.ValidateRoleParent(roleName, parentRole); err != nil {
			return RoleRecord{}, err
		}
		if parentRole == Meta {
			if err := tx.ensureParentSeed(Meta, Stamp(tx.now)); err != nil {
				return RoleRecord{}, err
			}
		}
	}
	var sets []string
	var args []any
	if workspaceID != "" {
		sets, args = append(sets, "pane_id = ?", "workspace_id = ?", "tab_id = ?"), append(args, paneID, workspaceID, tabID)
	}
	if parentRole != "" {
		sets, args = append(sets, "parent_role = ?"), append(args, parentRole)
	}
	res, err := tx.tx.ExecContext(tx.ctx, `UPDATE roles SET `+strings.Join(append(sets, "updated_at = ?"), ", ")+` WHERE role = ? AND state = 'active'`, append(args, Stamp(tx.now), roleName)...)
	if err != nil {
		return RoleRecord{}, classify(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return RoleRecord{}, newError(CodeRoleNotFound, "active role %q not found", roleName)
	}
	updated, _, err := tx.Role(roleName)
	return updated, err
}

// PauseRole sets a UTC RFC3339Nano pause deadline and optional reason on an active role.
func (tx *Tx) PauseRole(role string, until time.Time, reason string) (RoleRecord, error) {
	rec, ok, err := tx.Role(role)
	if err != nil {
		return RoleRecord{}, err
	}
	if !ok || rec.State != RoleActive {
		return RoleRecord{}, newError(CodeRoleNotFound, "active role %q not found", role)
	}
	if _, err := tx.tx.ExecContext(tx.ctx, `UPDATE roles SET paused_until = ?, pause_reason = ?, updated_at = ? WHERE role = ?`, Stamp(until), strings.TrimSpace(reason), Stamp(tx.now), role); err != nil {
		return RoleRecord{}, classify(err)
	}
	saved, _, err := tx.Role(role)
	return saved, err
}

// ResumeRole clears paused_until and pause_reason on an active role.
func (tx *Tx) ResumeRole(role string) error {
	rec, ok, err := tx.Role(role)
	if err != nil {
		return err
	}
	if !ok || rec.State != RoleActive {
		return newError(CodeRoleNotFound, "active role %q not found", role)
	}
	_, err = tx.tx.ExecContext(tx.ctx, `UPDATE roles SET paused_until = NULL, pause_reason = '', updated_at = ? WHERE role = ?`, Stamp(tx.now), role)
	return classify(err)
}

// ClearExpiredPauses clears expired pause windows on active roles and returns the cleared role names.
func (tx *Tx) ClearExpiredPauses(now time.Time) ([]string, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT role, paused_until FROM roles WHERE state = ? AND paused_until IS NOT NULL`, RoleActive)
	if err != nil {
		return nil, classify(err)
	}
	var expired []string
	for rows.Next() {
		var role, stamp string
		if err := rows.Scan(&role, &stamp); err != nil {
			rows.Close()
			return nil, classify(err)
		}
		if until, perr := time.Parse(time.RFC3339Nano, stamp); perr == nil && !now.Before(until) {
			expired = append(expired, role)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, classify(err)
	}
	ts := Stamp(now)
	for _, role := range expired {
		if _, err := tx.tx.ExecContext(tx.ctx, `UPDATE roles SET paused_until = NULL, pause_reason = '', updated_at = ? WHERE role = ?`, ts, role); err != nil {
			return nil, classify(err)
		}
	}
	return expired, nil
}
