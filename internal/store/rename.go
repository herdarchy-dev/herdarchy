package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// RenameRole moves the live store records of old to new. If supplied,
// beforeApply runs after the applying row is durable and before the move.
func RenameRole(ctx context.Context, root string, seed Seed, now time.Time, old, new string, beforeApply ...func() error) error {
	if len(beforeApply) > 1 {
		return fmt.Errorf("RenameRole accepts at most one beforeApply callback")
	}
	if err := ValidRole(old); err != nil {
		return err
	}
	if err := ValidRole(new); err != nil {
		return err
	}
	if old == new {
		return newError(CodeHierarchyRefused, "old and new roles are the same")
	}
	err := Write(ctx, root, seed, now, func(tx *Tx) error {
		role, ok, err := tx.Role(old)
		if err != nil {
			return err
		}
		if !ok || role.State != RoleActive {
			return newError(CodeRoleNotFound, "active role %q not found", old)
		}
		if _, ok, err := tx.Role(new); err != nil {
			return err
		} else if ok {
			return newError(CodeHierarchyRefused, "role %q already exists", new)
		}
		var reserved bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM role_renames WHERE (old_role=? OR old_role=?) AND state IN ('applying','applied'))`, old, new).Scan(&reserved); err != nil {
			return classify(err)
		}
		if reserved {
			return newError(CodeHierarchyRefused, "role name is already reserved by an alias")
		}
		_, err = tx.tx.ExecContext(tx.ctx, `INSERT INTO role_renames(old_role,new_role,state,created_at,updated_at) VALUES(?,?,'applying',?,?)`, old, new, Stamp(now), Stamp(now))
		return classify(err)
	})
	if err != nil {
		return err
	}
	markAborted := func(cause error) error {
		abortCtx, cancel := context.WithTimeout(context.Background(), BusyTimeout)
		defer cancel()
		abortErr := Write(abortCtx, root, seed, now, func(tx *Tx) error {
			_, e := tx.tx.ExecContext(tx.ctx, `UPDATE role_renames SET state='aborted',updated_at=? WHERE old_role=? AND new_role=? AND state='applying'`, Stamp(now), old, new)
			return classify(e)
		})
		if abortErr != nil {
			return fmt.Errorf("rename failed: %w; recording abort failed: %v", cause, abortErr)
		}
		return cause
	}
	if len(beforeApply) == 1 && beforeApply[0] != nil {
		if err := beforeApply[0](); err != nil {
			return markAborted(err)
		}
	}
	err = Write(ctx, root, seed, now, func(tx *Tx) error {
		if _, err := tx.tx.ExecContext(tx.ctx, `PRAGMA defer_foreign_keys = ON`); err != nil {
			return err
		}
		updates := []struct {
			query string
			args  []any
		}{
			{`UPDATE roles SET parent_role=? WHERE parent_role=?`, []any{new, old}},
			{`UPDATE roles SET role=? WHERE role=?`, []any{new, old}},
			{`UPDATE role_turns SET role=? WHERE role=?`, []any{new, old}},
			{`UPDATE messages SET sender=CASE WHEN sender=? THEN ? ELSE sender END, recipient=CASE WHEN recipient=? THEN ? ELSE recipient END WHERE state IN ('sent','delivered') AND (sender=? OR recipient=?)`, []any{old, new, old, new, old, old}},
			{`UPDATE handoffs SET role=?,updated_at=? WHERE role=? AND state IN ('preparing','staged')`, []any{new, Stamp(now), old}},
			{`UPDATE evidence SET role=? WHERE role=?`, []any{new, old}},
			{`UPDATE capture_candidates SET role=?,updated_at=? WHERE role=?`, []any{new, Stamp(now), old}},
		}
		for _, u := range updates {
			if _, err := tx.tx.ExecContext(tx.ctx, u.query, u.args...); err != nil {
				return classify(err)
			}
		}
		res, err := tx.tx.ExecContext(tx.ctx, `UPDATE role_renames SET state='applied',updated_at=? WHERE old_role=? AND new_role=? AND state='applying'`, Stamp(now), old, new)
		if err != nil {
			return classify(err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return fmt.Errorf("rename record %q -> %q is not applying", old, new)
		}
		return nil
	})
	if err == nil {
		return nil
	}
	return markAborted(err)
}

func (t *Tx) resolveRoleAlias(role string) (string, bool, error) {
	name, seen := role, map[string]bool{}
	for {
		if seen[name] {
			return "", false, newError(CodeCorrupt, "role alias cycle at %q", name)
		}
		seen[name] = true
		var next string
		err := t.tx.QueryRowContext(t.ctx, `SELECT new_role FROM role_renames WHERE old_role=? AND state='applied'`, name).Scan(&next)
		if err == sql.ErrNoRows {
			return name, name != role, nil
		}
		if err != nil {
			return "", false, classify(err)
		}
		name = next
	}
}
