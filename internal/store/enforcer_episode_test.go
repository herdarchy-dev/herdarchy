package store_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func TestSyncPatrolEpisodeRules(t *testing.T) {
	type step struct {
		active []store.PatrolNoticeInput
		scope  *store.PatrolNoticeScope
		notes  int
		open   []string
		body   []string
	}
	n := func(machine, subject, kind, key string) store.PatrolNoticeInput {
		return store.PatrolNoticeInput{Machine: machine, Subject: subject, Kind: kind, EpisodeKey: "patrol:" + machine + ":" + subject + "/" + key, Body: machine + " " + kind + " next step"}
	}
	full := func(hosts ...string) *store.PatrolNoticeScope {
		return &store.PatrolNoticeScope{InspectedMachines: hosts, ListedMachines: hosts, MachineListComplete: true}
	}
	listing := func(hosts ...string) *store.PatrolNoticeScope {
		return &store.PatrolNoticeScope{ListedMachines: hosts, MachineListComplete: true}
	}
	cases := []struct {
		name  string
		steps []step
	}{
		{"outage recovery", []step{
			{[]store.PatrolNoticeInput{n("gpu-cedar", "worker-cedar", "blocked", "blocked"), n("gpu-cedar", "worker-ash", "api_error", "api_error")}, full("gpu-cedar"), 2, []string{"patrol:gpu-cedar:worker-ash/api_error", "patrol:gpu-cedar:worker-cedar/blocked"}, nil},
			{[]store.PatrolNoticeInput{n("gpu-cedar", "gpu-cedar", "ssh_timeout", "ssh_connection")}, listing("gpu-cedar"), 1, []string{"patrol:gpu-cedar:gpu-cedar/ssh_connection", "patrol:gpu-cedar:worker-ash/api_error", "patrol:gpu-cedar:worker-cedar/blocked"}, nil},
			{[]store.PatrolNoticeInput{n("gpu-cedar", "gpu-cedar", "ssh_auth_failed", "ssh_connection")}, listing("gpu-cedar"), 0, []string{"patrol:gpu-cedar:gpu-cedar/ssh_connection", "patrol:gpu-cedar:worker-ash/api_error", "patrol:gpu-cedar:worker-cedar/blocked"}, nil},
			{[]store.PatrolNoticeInput{n("gpu-cedar", "worker-cedar", "blocked", "blocked"), n("gpu-cedar", "worker-pine", "leftover_tab", "leftover_tab")}, full("gpu-cedar"), 1, []string{"patrol:gpu-cedar:worker-cedar/blocked", "patrol:gpu-cedar:worker-pine/leftover_tab"}, nil},
		}},
		{"group and removal", []step{
			{[]store.PatrolNoticeInput{n("gpu-maple", "gpu-maple", "ssh_timeout", "ssh_connection"), n("gpu-oak", "gpu-oak", "ssh_unreachable", "ssh_connection"), n("gpu-pine", "gpu-pine", "ssh_auth_failed", "ssh_connection")}, listing("gpu-maple", "gpu-oak", "gpu-pine"), 1, []string{"patrol:gpu-maple:gpu-maple/ssh_connection", "patrol:gpu-oak:gpu-oak/ssh_connection", "patrol:gpu-pine:gpu-pine/ssh_connection"}, []string{"gpu-maple", "ssh_timeout", "gpu-oak", "ssh_unreachable", "gpu-pine", "ssh_auth_failed", "next step"}},
			{[]store.PatrolNoticeInput{n("gpu-pine", "gpu-pine", "ssh_error", "ssh_connection")}, &store.PatrolNoticeScope{InspectedMachines: []string{"gpu-maple", "gpu-oak"}, ListedMachines: []string{"gpu-maple", "gpu-oak", "gpu-pine"}, MachineListComplete: true}, 0, []string{"patrol:gpu-pine:gpu-pine/ssh_connection"}, nil},
			{nil, full("gpu-maple", "gpu-oak"), 0, nil, nil},
		}},
		{"host failure changes", []step{
			{[]store.PatrolNoticeInput{n("gpu-ash", "gpu-ash", "ssh_cert_expired", "ssh_cert_expired")}, listing("gpu-ash"), 1, []string{"patrol:gpu-ash:gpu-ash/ssh_cert_expired"}, nil},
			{[]store.PatrolNoticeInput{n("gpu-ash", "gpu-ash", "invalid_snapshot", "invalid_snapshot")}, listing("gpu-ash"), 1, []string{"patrol:gpu-ash:gpu-ash/invalid_snapshot"}, nil},
		}},
		{"legacy keys", []step{
			{[]store.PatrolNoticeInput{n("gpu-cedar", "gpu-cedar", "ssh_auth_failed", "ssh_connection"), n("gpu-cedar", "ws-cedar", "dirty_orphan_worktree", "orphan_workspace")}, full("gpu-cedar"), 2, []string{"patrol:gpu-cedar:gpu-cedar/ssh_connection", "patrol:gpu-cedar:ws-cedar/orphan_workspace"}, nil},
			{nil, full("gpu-cedar"), 0, nil, nil},
			{[]store.PatrolNoticeInput{n("gpu-cedar", "gpu-cedar", "ssh_timeout", "ssh_timeout"), {EpisodeKey: "patrol:gpu-cedar:ws-cedar:w1:p1/orphan_worktree", Machine: "gpu-cedar", Subject: "ws-cedar", Kind: "orphan_worktree", Body: "legacy workspace"}}, nil, 2, []string{"patrol:gpu-cedar:gpu-cedar/ssh_timeout", "patrol:gpu-cedar:ws-cedar:w1:p1/orphan_worktree"}, nil},
			{[]store.PatrolNoticeInput{n("gpu-cedar", "gpu-cedar", "ssh_error", "ssh_connection"), n("gpu-cedar", "ws-cedar", "dirty_orphan_worktree", "orphan_workspace")}, full("gpu-cedar"), 0, []string{"patrol:gpu-cedar:gpu-cedar/ssh_connection", "patrol:gpu-cedar:ws-cedar/orphan_workspace"}, nil},
			{nil, full("gpu-cedar"), 0, nil, nil},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, root := context.Background(), evalTempDir(t)
			seed, base := store.Seed{Target: "solo", MachineID: "local"}, time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC)
			if _, err := store.Init(ctx, root, seed, base); err != nil {
				t.Fatal(err)
			}
			for i, s := range tc.steps {
				var sent []store.Message
				if err := store.Write(ctx, root, seed, base.Add(time.Duration(i)*time.Minute), func(tx *store.Tx) error {
					var err error
					sent, err = tx.SyncPatrolNotices("patrol:", s.active, s.scope)
					return err
				}); err != nil {
					t.Fatalf("step %d: %v", i, err)
				}
				if len(sent) != s.notes {
					t.Fatalf("step %d sent %d notes, want %d: %+v", i, len(sent), s.notes, sent)
				}
				for _, part := range s.body {
					if !strings.Contains(sent[0].Body, part) {
						t.Fatalf("step %d note lacks %q: %s", i, part, sent[0].Body)
					}
				}
				got := storetest.Rows(t, root, `SELECT episode_key FROM patrol_notices WHERE resolved_at='' ORDER BY episode_key`)
				if !slices.Equal(got, s.open) {
					t.Fatalf("step %d open keys=%v, want %v", i, got, s.open)
				}
			}
		})
	}
}
