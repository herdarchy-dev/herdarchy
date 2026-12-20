package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// RoleTitle is the role and oldest open ask addressed to a pane's role.
type RoleTitle struct {
	Role    string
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
			SELECT role FROM roles
			WHERE pane_id = ? AND state = 'active'
			ORDER BY role LIMIT 1
		)
		SELECT r.role, COALESCE(m.body, ''), COALESCE(m.message_id, '')
		FROM schema_version v
		JOIN matching_role r ON 1 = 1
		LEFT JOIN messages m ON m.seq = (
			SELECT seq FROM messages
			WHERE recipient = r.role
			  AND state IN ('sent', 'delivered')
			  AND kind IN ('ask', 'forward')
			ORDER BY seq LIMIT 1
		)
		WHERE v.version = ?`, pane, SchemaVersion).
		Scan(&title.Role, &title.AskBody, &title.AskID)
	if errors.Is(err, sql.ErrNoRows) {
		return RoleTitle{}, false, nil
	}
	if err != nil {
		return RoleTitle{}, false, interrupted(ctx, err)
	}
	return title, true, nil
}
