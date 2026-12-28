package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/remote"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func patrolSnapshot(issues ...patrolIssue) []byte {
	b, _ := json.Marshal(localPatrolSnapshot{CheckedAt: "2030-01-01T09:00:00Z", Issues: issues})
	return b
}

func patrolEpisodeRunner(h *harness, localErr, listErr error, ssh func() ([]byte, error)) {
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "ssh" {
			return ssh()
		}
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[{"name":"worker-cedar","agent":"codex","pane_id":"w1:p2","agent_status":"blocked"}]}}`), localErr
		case "pane list":
			return []byte(`{"result":{"panes":[]}}`), nil
		case "machine list":
			return []byte(`[{"label":"gpu-cedar","target":"gpu-cedar","enabled":true}]`), listErr
		}
		return nil, nil
	}
}

func patrolEpisodeReport(t *testing.T, h *harness, args ...string) remotePatrolReport {
	t.Helper()
	if code := h.run(append([]string{"patrol", "--remotes", "--json"}, args...)...); code != ExitOK {
		t.Fatalf("patrol exit=%d stderr=%s", code, h.stderr.String())
	}
	var report remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func TestPatrolLeadNoticeDoesNotCountAsMeta(t *testing.T) {
	h := newPatrolHarness(t, "")
	h.env = map[string]string{"HOME": h.env["HOME"], "XDG_CONFIG_HOME": h.configHome, "XDG_STATE_HOME": h.stateHome}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		if _, err := tx.RegisterRole(store.RoleRecord{Role: "lead-fixture", ParentRole: store.Meta, Tier: store.TierLead}); err != nil {
			return err
		}
		_, err := tx.RegisterRole(store.RoleRecord{Role: "worker-fixture", ParentRole: "lead-fixture", Tier: store.TierWorker})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	env := Env{Getenv: func(k string) string { return h.env[k] }, Runner: h.runner, Now: h.now}
	if got := notifyMetaPatrolIssues(context.Background(), env, h.now(), []patrolIssue{{Machine: "local", Kind: "blocked", Subject: "worker-fixture", Title: "blocked", Detail: "review"}}, nil); got != 0 {
		t.Fatalf("Meta notified count = %d, want 0 for a Lead-only notice", got)
	}
}

func TestPatrolUninspectedHostsKeepEpisodesOpen(t *testing.T) {
	for _, name := range []string{"ssh failure", "slow command", "invalid config", "invalid snapshot", "remote herdr unavailable", "machine list failure", "local herdr unavailable", "local only"} {
		t.Run(name, func(t *testing.T) {
			h := newPatrolHarness(t, "")
			mode := "finding"
			var localErr, listErr error
			ssh := func() ([]byte, error) {
				switch mode {
				case "finding":
					return patrolSnapshot(patrolIssue{Kind: "blocked", Subject: "worker-cedar", Title: "blocked", Detail: "review"}), nil
				case "ssh failure":
					return nil, &command.ExitError{Name: "ssh", Code: 255, Stderr: "Connection timed out"}
				case "slow command":
					return nil, context.DeadlineExceeded
				case "invalid config":
					return nil, remote.ErrConfig
				case "invalid snapshot":
					return []byte(`{}`), nil
				case "remote herdr unavailable":
					b, _ := json.Marshal(localPatrolSnapshot{CheckedAt: "2030-01-01T09:00:00Z", Error: "herdr unavailable", Issues: []patrolIssue{{Kind: "herdr_unavailable", Subject: "local", Title: "herdr unavailable", Detail: "retry"}}})
					return b, nil
				default:
					return patrolSnapshot(), nil
				}
			}
			patrolEpisodeRunner(h, nil, nil, ssh)
			patrolEpisodeReport(t, h)
			mode = name
			if name == "machine list failure" {
				listErr = errors.New("machine list failed")
			}
			if name == "local herdr unavailable" {
				localErr = errors.New("herdr unavailable")
			}
			if name == "local only" {
				mode = "clear"
				patrolEpisodeRunner(h, nil, nil, ssh)
				patrolEpisodeReport(t, h, "--local-only")
			} else {
				patrolEpisodeRunner(h, localErr, listErr, ssh)
				report := patrolEpisodeReport(t, h)
				if name == "ssh failure" {
					if report.Issues[0].Kind != "ssh_timeout" {
						t.Fatalf("JSON kind=%q", report.Issues[0].Kind)
					}
					feed, err := os.ReadFile(filepath.Join(h.env["HOME"], ".local/state/inbox/feeds/herdarchy-patrol.json"))
					if err != nil || !strings.Contains(string(feed), "ssh_timeout") || h.run("patrol", "--remotes") != ExitOK || !strings.Contains(h.stdout.String(), "ssh_timeout") {
						t.Fatalf("feed or terminal lost exact SSH code: %s / %s", feed, h.stdout.String())
					}
				}
			}
			machine, subject := "gpu-cedar", "worker-cedar"
			if name == "local herdr unavailable" {
				machine = "local"
			}
			if got := h.rows("SELECT count(*) FROM patrol_notices WHERE machine=? AND subject=? AND kind='blocked' AND resolved_at=''", machine, subject); got[0] != "1" {
				t.Fatalf("finding was resolved without inspection: %v", got)
			}
		})
	}
}

func TestPatrolOrphanEpisodeKeepsDisplayedKindAndCount(t *testing.T) {
	h := newPatrolHarness(t, "")
	kind := "orphan_worktree"
	pane := "w1:p1"
	ssh := func() ([]byte, error) {
		title, detail := "[local] orphan_worktree: ws-cedar", "dirty_files=0"
		if kind == "dirty_orphan_worktree" {
			title, detail = "[local] dirty_orphan_worktree: ws-cedar (4 dirty file(s))", "dirty_files=4"
		}
		return patrolSnapshot(patrolIssue{Kind: kind, Subject: "ws-cedar", PaneID: pane, Title: title, Detail: detail}), nil
	}
	patrolEpisodeRunner(h, nil, nil, ssh)
	if got := patrolEpisodeReport(t, h).MetaNotified; got < 1 {
		t.Fatalf("initial orphan finding sent no note: %d", got)
	}
	kind = "dirty_orphan_worktree"
	pane = "w1:p9"
	patrolEpisodeRunner(h, nil, nil, ssh)
	report := patrolEpisodeReport(t, h)
	if report.MetaNotified != 0 || report.Issues[0].Kind != kind || !strings.Contains(report.Issues[0].Title, "4 dirty file(s)") {
		t.Fatalf("dirty transition output=%+v", report)
	}
	feed, err := os.ReadFile(filepath.Join(h.env["HOME"], ".local/state/inbox/feeds/herdarchy-patrol.json"))
	if err != nil || !strings.Contains(string(feed), kind) || !strings.Contains(string(feed), "4 dirty file(s)") {
		t.Fatalf("feed lost current kind or file count: %s (%v)", feed, err)
	}
	if code := h.run("patrol", "--remotes"); code != ExitOK || !strings.Contains(h.stdout.String(), kind) || !strings.Contains(h.stdout.String(), "dirty_files=4") {
		t.Fatalf("terminal output lost current kind or file count: %s (%d)", h.stdout.String(), code)
	}
	kind = "orphan_worktree"
	patrolEpisodeRunner(h, nil, nil, ssh)
	if got := patrolEpisodeReport(t, h).MetaNotified; got != 0 {
		t.Fatalf("dirty-to-clean transition sent %d notes", got)
	}
	if got := h.rows("SELECT count(*) FROM patrol_notices WHERE episode_key='patrol:gpu-cedar:ws-cedar/orphan_workspace' AND resolved_at='' "); got[0] != "1" {
		t.Fatalf("workspace did not keep one open episode: %v", got)
	}
}
