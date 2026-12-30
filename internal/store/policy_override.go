package store

import (
	"database/sql"
	"strconv"
	"strings"
	"time"
)

const (
	OverrideWorkerKind          = "worker_kind"
	OverrideReviewBackend       = "review_backend"
	OverrideMaxConcurrentPrefix = "max_concurrent:"
	MaxPolicyOverrideTTL        = 24 * time.Hour
)

type PolicyOverride struct {
	Key       string `json:"key"`
	Value     string `json:"value"`
	Reason    string `json:"reason"`
	SetBy     string `json:"set_by"`
	ExpiresAt string `json:"expires_at"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

type PolicyOverrideEvent struct {
	EventID   int64   `json:"event_id"`
	Key       string  `json:"override_key"`
	Action    string  `json:"action"`
	Value     string  `json:"value"`
	Reason    string  `json:"reason"`
	Actor     string  `json:"actor"`
	ExpiresAt *string `json:"expires_at,omitempty"`
	At        string  `json:"at"`
}

// ValidOverrideKeyValue reports whether value is valid for key.
func ValidOverrideKeyValue(key, value string) error {
	kindValue := value == "claude" || value == "codex" || value == "agy"
	valid := (key == OverrideWorkerKind || key == OverrideReviewBackend) && kindValue
	if strings.HasPrefix(key, OverrideMaxConcurrentPrefix) && ValidOverrideKey(key) {
		n, err := strconv.Atoi(value)
		valid = value != "" && strings.Trim(value, "0123456789") == "" && err == nil && n >= 0
	}
	if !valid {
		return newError(CodePolicyRefused, "invalid policy override %q=%q", key, value)
	}
	return nil
}

// ValidOverrideKey reports whether key names a policy override.
func ValidOverrideKey(key string) bool {
	if key == OverrideWorkerKind || key == OverrideReviewBackend ||
		key == OverrideMaxConcurrentPrefix+"claude" || key == OverrideMaxConcurrentPrefix+"codex" || key == OverrideMaxConcurrentPrefix+"agy" {
		return true
	}
	profile, ok := strings.CutPrefix(key, OverrideMaxConcurrentPrefix+"profile:")
	if !ok || len(profile) < 1 || len(profile) > 64 {
		return false
	}
	for i := 0; i < len(profile); i++ {
		c := profile[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
func nonemptyActor(actor string) (string, error) {
	if actor = strings.TrimSpace(actor); actor != "" {
		return actor, nil
	}
	return "", newError(CodePolicyRefused, "policy override actor must not be empty")
}
func scanPolicyOverride(row interface{ Scan(...any) error }) (o PolicyOverride, err error) {
	err = row.Scan(&o.Key, &o.Value, &o.ExpiresAt, &o.Reason, &o.SetBy, &o.CreatedAt, &o.UpdatedAt)
	return
}

const policyOverrideColumns = `override_key,value,expires_at,reason,set_by,created_at,updated_at`

func (tx *Tx) addPolicyOverrideEvent(key, action, value string, expires any, reason, actor string) error {
	_, err := tx.tx.ExecContext(tx.ctx, `INSERT INTO policy_override_events(override_key,action,value,expires_at,reason,actor,at) VALUES(?,?,?,?,?,?,?)`, key, action, value, expires, reason, actor, Stamp(tx.now))
	return classify(err)
}

// SetPolicyOverride validates and upserts an override and appends its audit event.
func (tx *Tx) SetPolicyOverride(key, value string, expiresAt time.Time, reason, actor string) (PolicyOverride, error) {
	if err := ValidOverrideKeyValue(key, value); err != nil {
		return PolicyOverride{}, err
	}
	actor, err := nonemptyActor(actor)
	if err != nil {
		return PolicyOverride{}, err
	}
	if !expiresAt.After(tx.now) || expiresAt.After(tx.now.Add(MaxPolicyOverrideTTL)) {
		return PolicyOverride{}, newError(CodePolicyRefused, "policy override expiry must be in the next %s", MaxPolicyOverrideTTL)
	}
	reason = strings.TrimSpace(reason)
	expires, now := Stamp(expiresAt), Stamp(tx.now)
	_, err = tx.tx.ExecContext(tx.ctx, `INSERT INTO policy_overrides(override_key,value,expires_at,reason,set_by,created_at,updated_at) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(override_key) DO UPDATE SET value=excluded.value,expires_at=excluded.expires_at,reason=excluded.reason,set_by=excluded.set_by,updated_at=excluded.updated_at`, key, value, expires, reason, actor, now, now)
	if err != nil {
		return PolicyOverride{}, classify(err)
	}
	if err := tx.addPolicyOverrideEvent(key, "set", value, expires, reason, actor); err != nil {
		return PolicyOverride{}, err
	}
	o, err := scanPolicyOverride(tx.tx.QueryRowContext(tx.ctx, `SELECT `+policyOverrideColumns+` FROM policy_overrides WHERE override_key=?`, key))
	return o, classify(err)
}

func (tx *Tx) clearPolicyOverride(o PolicyOverride, action, reason, actor string) error {
	if _, err := tx.tx.ExecContext(tx.ctx, `DELETE FROM policy_overrides WHERE override_key=?`, o.Key); err != nil {
		return classify(err)
	}
	return tx.addPolicyOverrideEvent(o.Key, action, o.Value, o.ExpiresAt, reason, actor)
}
func readPolicyOverrides(rows *sql.Rows) ([]PolicyOverride, error) {
	defer rows.Close()
	out := []PolicyOverride{}
	for rows.Next() {
		o, err := scanPolicyOverride(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}
func policyOverridesAt(list []PolicyOverride, now time.Time, expired bool) ([]PolicyOverride, error) {
	out := []PolicyOverride{}
	for _, o := range list {
		until, err := time.Parse(time.RFC3339Nano, o.ExpiresAt)
		if err != nil {
			return nil, err
		}
		if now.Before(until) != expired {
			out = append(out, o)
		}
	}
	return out, nil
}

// ClearPolicyOverride removes one existing override and records the action.
func (tx *Tx) ClearPolicyOverride(key, reason, actor string) (bool, error) {
	if !ValidOverrideKey(key) {
		return false, newError(CodePolicyRefused, "invalid policy override key %q", key)
	}
	list, err := tx.clearPolicyOverrides(`SELECT `+policyOverrideColumns+` FROM policy_overrides WHERE override_key=?`, "clear", reason, actor, nil, key)
	return len(list) > 0, err
}
func (tx *Tx) clearPolicyOverrides(query, action, reason, actor string, expiredAt *time.Time, args ...any) ([]PolicyOverride, error) {
	actor, err := nonemptyActor(actor)
	if err != nil {
		return nil, err
	}
	rows, err := tx.tx.QueryContext(tx.ctx, query, args...)
	if err != nil {
		return nil, classify(err)
	}
	list, err := readPolicyOverrides(rows)
	if err != nil {
		return nil, classify(err)
	}
	if expiredAt != nil {
		list, err = policyOverridesAt(list, *expiredAt, true)
		if err != nil {
			return nil, classify(err)
		}
	}
	for _, o := range list {
		why := reason
		if action == "expired" {
			why = o.Reason
		}
		if err := tx.clearPolicyOverride(o, action, strings.TrimSpace(why), actor); err != nil {
			return nil, err
		}
	}
	return list, nil
}

// ClearAllPolicyOverrides removes all active overrides and records each clear.
func (tx *Tx) ClearAllPolicyOverrides(reason, actor string) (int, error) {
	overrides, err := tx.clearPolicyOverrides(`SELECT `+policyOverrideColumns+` FROM policy_overrides ORDER BY override_key`, "clear", reason, actor, nil)
	if err != nil {
		return 0, err
	}
	return len(overrides), nil
}

// ClearExpiredPolicyOverrides removes overrides expiring at or before now and records each expiration.
func (tx *Tx) ClearExpiredPolicyOverrides(now time.Time, actor string) ([]PolicyOverride, error) {
	return tx.clearPolicyOverrides(`SELECT `+policyOverrideColumns+` FROM policy_overrides ORDER BY override_key`, "expired", "", actor, &now)
}

// ActivePolicyOverrides returns overrides whose expiry is after now.
func (s *Snapshot) ActivePolicyOverrides(now time.Time) ([]PolicyOverride, error) {
	rows, err := s.tx.QueryContext(s.ctx, `SELECT `+policyOverrideColumns+` FROM policy_overrides ORDER BY override_key`)
	if err != nil {
		return nil, classify(err)
	}
	list, err := readPolicyOverrides(rows)
	if err != nil {
		return nil, classify(err)
	}
	active, err := policyOverridesAt(list, now, false)
	return active, classify(err)
}

// ListPolicyOverrideEvents returns the newest events first; nonpositive limits return none.
func (s *Snapshot) ListPolicyOverrideEvents(limit int) ([]PolicyOverrideEvent, error) {
	if limit <= 0 {
		return []PolicyOverrideEvent{}, nil
	}
	rows, err := s.tx.QueryContext(s.ctx, `SELECT event_id,override_key,action,value,expires_at,reason,actor,at FROM policy_override_events ORDER BY event_id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, classify(err)
	}
	defer rows.Close()
	out := []PolicyOverrideEvent{}
	for rows.Next() {
		var e PolicyOverrideEvent
		var expires sql.NullString
		if err := rows.Scan(&e.EventID, &e.Key, &e.Action, &e.Value, &expires, &e.Reason, &e.Actor, &e.At); err != nil {
			return nil, classify(err)
		}
		if expires.Valid {
			e.ExpiresAt = &expires.String
		}
		out = append(out, e)
	}
	return out, classify(rows.Err())
}

// QuotaBlockedLeads returns the active local Leads that have an unresolved
// local api_quota_limit patrol episode.
func (s *Snapshot) QuotaBlockedLeads() ([]string, error) {
	rows, err := s.tx.QueryContext(s.ctx, `SELECT role FROM roles WHERE tier=? AND state=? AND machine IN ('local',(SELECT machine_id FROM store WHERE singleton=1))
		AND role IN (SELECT subject FROM patrol_notices WHERE machine='local' AND kind='api_quota_limit' AND resolved_at='') ORDER BY role`, TierLead, RoleActive)
	if err != nil {
		return nil, classify(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var role string
		if err := rows.Scan(&role); err != nil {
			return nil, classify(err)
		}
		out = append(out, role)
	}
	return out, classify(rows.Err())
}

// ActiveLocalWorkerCountByKind counts active local worker-tier roles of kind.
func (s *Snapshot) ActiveLocalWorkerCountByKind(kind string) (count int, err error) {
	err = s.tx.QueryRowContext(s.ctx, `SELECT count(*) FROM roles WHERE tier=? AND state=? AND machine IN ('local',(SELECT machine_id FROM store WHERE singleton=1)) AND agent_kind=?`, TierWorker, RoleActive, kind).Scan(&count)
	return count, classify(err)
}

// ActiveLocalRoleCountBySpawnProfile counts active local roles using profile.
func (s *Snapshot) ActiveLocalRoleCountBySpawnProfile(profile string) (count int, err error) {
	err = s.tx.QueryRowContext(s.ctx, `SELECT count(*) FROM roles WHERE state=? AND machine IN ('local',(SELECT machine_id FROM store WHERE singleton=1)) AND spawn_profile=?`, RoleActive, profile).Scan(&count)
	return count, classify(err)
}
