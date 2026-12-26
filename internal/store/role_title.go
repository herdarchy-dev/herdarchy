package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// RoleTitle is the role identity and the open ask or forward most recently shown to it.
type RoleTitle struct {
	Role    string
	Tier    string
	AskBody string
	AskID   string
}

// RoleTitleForPane reads the current title data for pane from the local
// store. It performs one read-only query with a 200ms busy timeout and does
// not migrate, create, or modify the store.
func RoleTitleForPane(ctx context.Context, root, pane string) (RoleTitle, bool, error) {
	if pane == "" {
		return RoleTitle{}, false, nil
	}
	path, err := checkLayout(root)
	if err != nil {
		return RoleTitle{}, false, err
	}
	db, err := sql.Open("sqlite", dsnWithBusyTimeout(path, true, 200*time.Millisecond))
	if err != nil {
		return RoleTitle{}, false, classify(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	var title RoleTitle
	err = db.QueryRowContext(ctx, `
		WITH schema_version AS (
			SELECT max(version_id) AS version
			FROM goose_db_version
			WHERE is_applied = 1
		), matching_role AS (
			SELECT role, tier FROM roles
			WHERE pane_id = ? AND state = 'active'
			ORDER BY role LIMIT 1
		)
		SELECT r.role, r.tier, COALESCE(m.body, ''), COALESCE(m.message_id, '')
		FROM schema_version v
		JOIN matching_role r ON 1 = 1
		LEFT JOIN messages m ON m.seq = (
			SELECT m2.seq FROM messages m2
			LEFT JOIN verdict_requests vr ON vr.message_id = m2.message_id
			WHERE m2.recipient = r.role
			  AND `+deliverableMessageStatePredicate("m2.state")+`
			  AND m2.kind IN ('ask', 'forward')
			ORDER BY (vr.at IS NULL), vr.at DESC, m2.seq
			LIMIT 1
		)
		WHERE v.version = ?`, pane, SchemaVersion).
		Scan(&title.Role, &title.Tier, &title.AskBody, &title.AskID)
	if errors.Is(err, sql.ErrNoRows) {
		return RoleTitle{}, false, nil
	}
	if err != nil {
		return RoleTitle{}, false, interrupted(ctx, err)
	}
	return title, true, nil
}
