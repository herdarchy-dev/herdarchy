package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

// deployment is the active local target and the state root it selects.
type deployment struct {
	local       config.Local
	root        string
	taskCommand string
	cfg         config.Config
}

// loadDeployment reads the protected private.toml and resolves the state
// root of its local target.
func loadDeployment(env Env) (deployment, *failure) {
	dir, err := xdg.ConfigDir(env.Getenv)
	if err != nil {
		return deployment{}, &failure{code: "config_missing", scope: "config", exit: ExitError,
			message: err.Error(), next: "Set XDG_CONFIG_HOME or HOME to an absolute path."}
	}
	path := filepath.Join(dir, config.PrivateFile)
	cfg, err := config.LoadProtected(dir)
	if err == nil {
		var local config.Local
		local, err = cfg.LocalTarget()
		if err == nil {
			d, f := resolveRoot(env, local)
			d.taskCommand = strings.TrimSpace(cfg.Mail.TaskCommand)
			d.cfg = cfg
			return d, f
		}
	}
	var pe *config.ProtectionError
	switch {
	case errors.Is(err, config.ErrNoPrivateFile), errors.Is(err, config.ErrNoDeployment):
		return deployment{}, &failure{code: "config_missing", scope: "config", exit: ExitError, message: err.Error(),
			next: fmt.Sprintf("Install %s with a [deployment] table that names the local target.", path)}
	case errors.As(err, &pe):
		return deployment{}, &failure{
			code: "config_unprotected", scope: "config", exit: ExitError, message: err.Error(),
			next: fmt.Sprintf(
				"Make %s a regular file owned by you with mode 0600, in a directory owned "+
					"by you that others cannot write, with no symbolic link on the path.", path),
		}
	default:
		return deployment{}, &failure{code: "config_invalid", scope: "config", exit: ExitError, message: err.Error(),
			next: "Fix the named key in the named file."}
	}
}

func resolveRoot(env Env, local config.Local) (deployment, *failure) {
	root := local.StateRoot
	if root == "" {
		var err error
		if root, err = xdg.StateDir(env.Getenv); err != nil {
			return deployment{}, storeFailure(&store.Error{Code: store.CodeUnsafePath, Err: err})
		}
	}
	return deployment{local: local, root: root}, nil
}

func (d deployment) seed() store.Seed {
	return store.Seed{Target: d.local.Target, MachineID: d.local.MachineID}
}

// reportStore is the next action for a store that only the user can set
// right.
const reportStore = "Stop and report this to the user. Do not change private.toml or the state root."

// storeNext is the next action for each store error code.
var storeNext = map[string]string{
	store.CodeMissing: "Stop and report this to the user. Run 'herdarchy store init --target TARGET' " +
		"for the local target only when the user confirms that this machine has no store yet.",
	store.CodeUnenrolled:         reportStore,
	store.CodeEnrollmentMismatch: reportStore,
	store.CodeSchemaUnsupported:  "Stop and report this to the user. Do not move the store files or run store init.",
	store.CodeSchemaTooNew:       "Stop and report this to the user. Do not move the store files or run store init.",
	store.CodeCorrupt:            reportStore,
	store.CodeBusy:               "Retry when the store is no longer locked.",
	store.CodeUnsafePath: "Make the state root a directory owned by you with mode 0700 " +
		"and its files mode 0600, with no symbolic link on the path.",
	store.CodeAccessDenied: "Run as the user that owns the state root.",
	store.CodeMailRole: "Use a role name of 1 to 64 letters, digits, '.', '_' or '-' " +
		"other than user and patrol; the caller's role is the herdr agent name of its pane.",
	store.CodeMailToSelf: "Send the mail to another role.",
	store.CodeMailBody:   "Pass the body as arguments, or '-' and the body on standard input.",
	store.CodeMailDue: "Give an ask a --due time in the future (at most 4h ahead), " +
		"as +DURATION such as +30m or an RFC 3339 time.",
	store.CodeMailRe: "Give --re the ID of an ask or a reply to your role " +
		"that is not answered or closed yet. To continue after it is answered or closed, " +
		"send a new ask with 'herdarchy mail send --to <role> --ask ...'.",
	store.CodeDepCycle:           "Remove an edge that closes the dependency cycle, then retry.",
	store.CodeDepInvalid:         "Pass valid dependency references, conditions, and edge IDs.",
	store.CodeMailClose:          "Close only an open ask that your role sent, or an open reply or note sent to it.",
	store.CodeMailTask:           "Use a task ID of 1 to 128 characters with no whitespace or control characters.",
	store.CodeHierarchyRefused:   "Only meta or an active lead may spawn children; workers cannot spawn sub-agents.",
	store.CodeRoleNotFound:       "Check 'herdarchy worker list' for tracked roles.",
	store.CodeRoleNotCollectable: "Finish or close open asks and collect active child roles first, or pass --force.",
	store.CodeHandoffInvalid:     "Check 'herdarchy handoff status' for the current handoff state.",
	store.CodeEvidenceMissing:    "Run 'herdarchy evidence run|pr|deploy|render' (or 'herdarchy evidence waiver --reason ...') for the current HEAD first.",
	store.CodeDecisionDuplicate:  "Reuse the existing answered decision, or pass --supersede REASON to explicitly reopen it.",
	store.CodeApprovalRequired:   "Obtain user approval first: for merge, run 'herdarchy decision ask' and then 'herdarchy decision record'; other operations can be recorded directly.",
	store.CodeApprovalStaleHead:  "HEAD changed since approval was granted; request and record fresh approval for the current HEAD.",
	store.CodePolicyRefused:      "Adjust the command or flags to satisfy the configured worker/gate policy.",
	store.CodeReviewRequired:     "Run 'herdarchy review' for the current HEAD to obtain an ACCEPT verdict.",
	store.CodeReviewRejected:     "Address every blocker finding from the latest review and re-run 'herdarchy review'.",
}

// storeFailure reports a store error: mail_* codes are refusals of the
// mail, store_busy is temporary and the rest are errors.
func storeFailure(err error) *failure {
	var e *store.Error
	if !errors.As(err, &e) {
		e = &store.Error{Code: store.CodeCorrupt, Err: err}
	}
	f := &failure{code: e.Code, scope: "store", message: e.Error(), next: storeNext[e.Code], exit: ExitError}
	if e.Next != "" {
		f.next = e.Next
	}
	switch {
	case e.Code == store.CodeBusy:
		f.exit = ExitTempFail
	case strings.HasPrefix(e.Code, "mail_"):
		f.scope, f.exit = "mail", ExitRefused
	case strings.HasPrefix(e.Code, "dep_"):
		f.scope, f.exit = "dependency", ExitRefused
	case e.Code == store.CodeHierarchyRefused || e.Code == store.CodeRoleNotFound ||
		e.Code == store.CodeRoleNotCollectable || e.Code == store.CodeHandoffInvalid ||
		e.Code == store.CodeEvidenceMissing || e.Code == store.CodeDecisionDuplicate ||
		e.Code == store.CodeApprovalRequired || e.Code == store.CodeApprovalStaleHead ||
		e.Code == store.CodePolicyRefused ||
		e.Code == store.CodeReviewRequired || e.Code == store.CodeReviewRejected:
		f.scope, f.exit = "orchestration", ExitRefused
	}
	return f
}

func newStoreCmd(env Env) *cobra.Command {
	return newParent("store", "Create and manage the local store",
		newStoreInitCmd(env),
		newStoreMigrateCmd(env),
	)
}

const storeInitLong = `Create the store of the local target that private.toml names in
[deployment] local_target, and seed its identity: a new store ID and the
target's machine ID. TARGET must be that target.

The store is state.sqlite3 in the target's state_root, or in
$XDG_STATE_HOME/herdarchy (default ~/.local/state/herdarchy). Missing
directories are created with mode 0700.

Running it again for the same target returns the same store ID. A store
enrolled for another machine or target is refused.`

func newStoreInitCmd(env Env) *cobra.Command {
	var target string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "init --target TARGET",
		Short: "Create and enroll the local store",
		Long:  storeInitLong,
		Args:  cobra.NoArgs,
		PreRunE: func(*cobra.Command, []string) error {
			if target == "" {
				return errors.New("--target must not be empty")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runStoreInit(cmd.Context(), env, target, asJSON))
		},
	}
	cmd.Flags().StringVar(&target, "target", "", "the local target named by deployment.local_target")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	if err := cmd.MarkFlagRequired("target"); err != nil {
		panic(err)
	}
	return writesResult(cmd)
}

// storeInitData is the data of a store init result.
type storeInitData struct {
	StoreID   string `json:"store_id"`
	MachineID string `json:"machine_id"`
}

func runStoreInit(ctx context.Context, env Env, target string, asJSON bool) int {
	r := reply{command: "store init", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f == nil && target != d.local.Target {
		f = &failure{code: "config_target_mismatch", scope: "config", exit: ExitError,
			message: "--target is not the local target named by deployment.local_target",
			next:    "Pass the target that deployment.local_target names in private.toml."}
	}
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	id, err := store.Init(ctx, d.root, d.seed(), env.Now())
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	data := storeInitData{StoreID: id.StoreID, MachineID: id.MachineID}
	r.outcome, r.data = OutcomeOK, data
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "store_id   %s\nmachine_id %s\n", data.StoreID, data.MachineID)
		return err
	}
	return report(env, asJSON, r)
}

func newStoreMigrateCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Back up and upgrade the local store to the current schema version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runStoreMigrate(cmd.Context(), env, asJSON))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runStoreMigrate(ctx context.Context, env Env, asJSON bool) int {
	r := reply{command: "store migrate", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	res, err := store.Migrate(ctx, d.root, d.seed(), env.Now())
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	r.outcome, r.data = OutcomeOK, res
	r.human = func(w io.Writer) error {
		if res.AlreadyUp {
			_, err := fmt.Fprintf(w, "store already at schema version %d\n", res.ToVersion)
			return err
		}
		_, err := fmt.Fprintf(w, "migrated store from schema version %d to %d (backup: %s)\n",
			res.FromVersion, res.ToVersion, res.BackupPath)
		return err
	}
	return report(env, asJSON, r)
}
