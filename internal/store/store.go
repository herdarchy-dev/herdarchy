// Package store keeps the SQLite store of one owning machine.
//
// The store is FileName in an owner-only state root. Init creates and seeds
// it; Read opens a consistent read-only snapshot and Write one write
// transaction. All refuse a state root or file that other users could reach,
// and report every refusal as an *Error with a stable code.
package store

import (
	"cmp"
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"slices"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/herdarchy-dev/herdarchy/internal/config"
)

// FileName is the database file in the state root.
const FileName = "state.sqlite3"

// SchemaVersion is the schema this build reads and writes: the version of
// the last migration in migrations/.
const SchemaVersion = 11

// BusyTimeout bounds how long one invocation waits for a lock.
const BusyTimeout = time.Second

// Stable error codes.
const (
	CodeMissing            = "store_missing"
	CodeUnenrolled         = "store_unenrolled"
	CodeEnrollmentMismatch = "store_enrollment_mismatch"
	CodeSchemaUnsupported  = "schema_unsupported"
	CodeCorrupt            = "store_corrupt"
	CodeBusy               = "store_busy"
	CodeUnsafePath         = "store_unsafe_path"
	CodeAccessDenied       = "store_access_denied"
	// CodeSchemaTooNew: the store schema is newer than this build supports.
	CodeSchemaTooNew = "schema_too_new"

	// CodeMailRole: a role name is empty, malformed or reserved.
	CodeMailRole = "mail_invalid_role"
	// CodeMailToSelf: the sender and the recipient are the same role.
	CodeMailToSelf = "mail_to_self"
	// CodeMailBody: the body is empty.
	CodeMailBody = "mail_empty_body"
	// CodeMailDue: an ask has no due time in the future, or a note has one.
	CodeMailDue = "mail_invalid_due"
	// CodeMailRe: the message that mail is sent on is not an open ask or
	// reply to the sender.
	CodeMailRe = "mail_invalid_re"
	// CodeMailClose: the message is not open, or the caller may not close
	// it.
	CodeMailClose = "mail_cannot_close"
	// CodeMailTask: a task ID is malformed.
	CodeMailTask = "mail_invalid_task"
	// CodeHierarchyRefused: a role hierarchy rule (D-1 Option A) refused the action.
	CodeHierarchyRefused = "hierarchy_refused"
	// CodeRoleNotFound: the named role is not tracked in the store.
	CodeRoleNotFound = "role_not_found"
	// CodeRoleNotCollectable: a role still has open asks or active child roles.
	CodeRoleNotCollectable = "role_not_collectable"
	// CodeHandoffInvalid: a handoff transition is not allowed in the current state.
	CodeHandoffInvalid = "handoff_invalid"
	// CodeEvidenceMissing: a required real-target evidence record is missing or stale.
	CodeEvidenceMissing = "evidence_missing"
	// CodeDecisionDuplicate: a decision or question with this key was already answered.
	CodeDecisionDuplicate = "decision_duplicate"
	// CodeApprovalRequired: no valid approval decision exists for this operation.
	CodeApprovalRequired = "approval_required"
	// CodeApprovalStaleHead: an approval exists, but HEAD changed since it was granted.
	CodeApprovalStaleHead = "approval_stale_head"
	// CodePolicyRefused: a configured worker or gate policy refused the invocation.
	CodePolicyRefused = "policy_refused"
	// CodeReviewRequired: no valid ACCEPT review exists for the target HEAD.
	CodeReviewRequired = "review_required"
	// CodeReviewRejected: the independent reviewer returned REJECT.
	CodeReviewRejected = "review_rejected"
)

// Error is a refusal with a stable code.
type Error struct {
	Code string
	Err  error
	// Next is the next action when the cause calls for a specific one;
	// empty means the usual next action for Code.
	Next string
}

func (e *Error) Error() string { return e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

func newError(code string, format string, args ...any) *Error {
	return &Error{Code: code, Err: fmt.Errorf(format, args...)}
}

// Seed is the enrollment that Init records.
type Seed struct {
	Target    string
	MachineID string
	Routes    []Route
}

// Route is an expected peer route.
type Route struct {
	ID        string
	MachineID string
	StoreID   string
	// Kinds are the covered evidence kinds, in the order of Kinds.
	Kinds []string
}

// Kinds are the evidence kinds a route can cover, in display order.
var Kinds = config.CoverageKinds

// Identity is the persisted enrollment.
type Identity struct {
	StoreID        string
	MachineID      string
	Target         string
	TargetRevision int64
	// Routes are ordered by ID.
	Routes []Route
}

// Matches reports whether the identity records the enrollment in seed.
func (id Identity) Matches(seed Seed) bool {
	routes := normalize(seed.Routes)
	return id.MachineID == seed.MachineID && id.Target == seed.Target &&
		slices.EqualFunc(id.Routes, routes, func(a, b Route) bool {
			return a.ID == b.ID && a.MachineID == b.MachineID &&
				a.StoreID == b.StoreID && slices.Equal(a.Kinds, b.Kinds)
		})
}

// normalize orders routes by ID and kinds by Kinds.
func normalize(routes []Route) []Route {
	out := make([]Route, len(routes))
	for i, r := range routes {
		r.Kinds = config.SortCoverage(r.Kinds)
		out[i] = r
	}
	slices.SortFunc(out, func(a, b Route) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

//go:embed migrations/*.sql
var migrations embed.FS

func migrate(ctx context.Context, db *sql.DB) error {
	fsys, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return err
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, db, fsys, goose.WithDisableGlobalRegistry(true))
	if err != nil {
		return err
	}
	_, err = p.Up(ctx)
	return err
}

// dsn returns the data source name of the database at path. A read-only
// connection cannot write or create the file. A read-write connection
// begins every transaction IMMEDIATE, so a second writer waits for the
// lock at BEGIN instead of failing at its first write.
func dsn(path string, readOnly bool) string {
	return dsnWithBusyTimeout(path, readOnly, BusyTimeout)
}

func dsnWithBusyTimeout(path string, readOnly bool, busyTimeout time.Duration) string {
	q := url.Values{}
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeout.Milliseconds()))
	if readOnly {
		q.Set("mode", "ro")
	} else {
		q.Set("mode", "rw")
		q.Set("_txlock", "immediate")
		q.Add("_pragma", "journal_mode(WAL)")
		q.Add("_pragma", "synchronous(FULL)")
	}
	q.Add("_pragma", "foreign_keys(1)")
	return "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + q.Encode()
}

// checkVersion reports schema_unsupported for a missing or older schema and
// schema_too_new when the database is newer than SchemaVersion.
func checkVersion(ctx context.Context, tx *sql.Tx) error {
	var tables int
	err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = ?`, goose.DefaultTablename).Scan(&tables)
	if err != nil {
		return err
	}
	if tables == 0 {
		return newError(CodeSchemaUnsupported, "the database has no schema version record")
	}
	versions, err := database.NewStore(goose.DialectSQLite3, goose.DefaultTablename)
	if err != nil {
		return err
	}
	v, err := versions.GetLatestVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v > SchemaVersion {
		return newError(CodeSchemaTooNew,
			"the database has schema version %d; this build supports %d", v, SchemaVersion)
	}
	if v < SchemaVersion {
		return newError(CodeSchemaUnsupported,
			"the database has schema version %d; this build supports %d and does not migrate older stores automatically",
			v, SchemaVersion)
	}
	if v != SchemaVersion {
		return newError(CodeSchemaUnsupported,
			"the database has schema version %d; this build supports %d", v, SchemaVersion)
	}
	return nil
}

// commit commits tx. When ctx has ended, database/sql has rolled tx back,
// and Commit may say only that the transaction is done, which classify
// would take for a corrupt store. The command was interrupted: that is
// store_busy, and the store kept nothing of the transaction.
func commit(ctx context.Context, tx *sql.Tx) error {
	return interrupted(ctx, tx.Commit())
}

// interrupted classifies err, the error of a write that the store did not
// keep. When ctx has ended, the command was interrupted, whatever err says:
// that is store_busy.
func interrupted(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return &Error{Code: CodeBusy, Err: fmt.Errorf("the command stopped before the store committed: %w", ctx.Err()),
			Next: "Run the command again: the store kept nothing of this run."}
	}
	return classify(err)
}

// classify gives err a stable code. An error without a better code means the
// store does not hold what its schema promises.
func classify(err error) error {
	var e *Error
	if err == nil || errors.As(err, &e) {
		return err
	}
	if errors.Is(err, fs.ErrPermission) {
		return &Error{Code: CodeAccessDenied, Err: err}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return &Error{Code: CodeBusy, Err: err}
	}
	var se *sqlite.Error
	if errors.As(err, &se) {
		switch se.Code() & 0xff {
		case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED:
			return &Error{Code: CodeBusy, Err: err}
		case sqlite3.SQLITE_PERM, sqlite3.SQLITE_AUTH, sqlite3.SQLITE_CANTOPEN, sqlite3.SQLITE_READONLY:
			return &Error{Code: CodeAccessDenied, Err: err}
		}
	}
	return &Error{Code: CodeCorrupt, Err: err}
}
