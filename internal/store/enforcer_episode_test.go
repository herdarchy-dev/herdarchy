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

func TestSyncPatrolNoticesLeadFirstAndEscalatesOnce(t *testing.T) {
	for _, tc := range []struct {
		name, prefix, kind, key string
		wakes                   bool
	}{
		{name: "blocked sweep", prefix: "sweep:", kind: "blocked", key: "sweep:ask-fixture/blocked"},
		{name: "leftover tab patrol", prefix: "patrol:", kind: "leftover_tab", key: "patrol:local:worker-fixture/leftover_tab"},
		{name: "past due sweep", prefix: "sweep:", kind: "past_due", key: "sweep:ask-fixture/past_due", wakes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, seed, base := initPatrolLeadFixture(t)
			active := []store.PatrolNoticeInput{{
				EpisodeKey: tc.key, Machine: "local", Kind: tc.kind, Subject: "worker-fixture", Body: "fixture finding",
			}}

			sent := syncEpisodeAt(t, root, seed, base, tc.prefix, active)
			if len(sent) != 1 || sent[0].To != "lead-fixture" || sent[0].Wakes != tc.wakes {
				t.Fatalf("initial notice = %+v; want one note to the Lead with wakes %v", sent, tc.wakes)
			}
			if sent = syncEpisodeAt(t, root, seed, base.Add(59*time.Minute), tc.prefix, active); len(sent) != 0 {
				t.Fatalf("notice before 60 minutes = %+v; want none", sent)
			}
			if sent = syncEpisodeAt(t, root, seed, base.Add(60*time.Minute), tc.prefix, active); len(sent) != 1 || sent[0].To != store.Meta || !sent[0].Wakes {
				t.Fatalf("notice at 60 minutes = %+v; want one waking note to Meta", sent)
			}
			if sent = syncEpisodeAt(t, root, seed, base.Add(61*time.Minute), tc.prefix, active); len(sent) != 0 {
				t.Fatalf("notice after escalation = %+v; want none", sent)
			}
			first := "lead-fixture|0"
			if tc.wakes {
				first = "lead-fixture|1"
			}
			got := storetest.Rows(t, root, `SELECT recipient || '|' || wakes FROM messages WHERE sender='patrol' ORDER BY seq`)
			if !slices.Equal(got, []string{first, "meta|1"}) {
				t.Fatalf("notice recipients = %v", got)
			}
			if sent = syncEpisodeAt(t, root, seed, base.Add(62*time.Minute), tc.prefix, nil); len(sent) != 0 {
				t.Fatalf("cleared episode sent notices: %+v", sent)
			}
			if open := storetest.Rows(t, root, `SELECT episode_key FROM patrol_notices WHERE resolved_at=''`); len(open) != 0 {
				t.Fatalf("open episodes after clearing = %v", open)
			}
			if sent = syncEpisodeAt(t, root, seed, base.Add(63*time.Minute), tc.prefix, active); len(sent) != 1 || sent[0].To != "lead-fixture" || sent[0].Wakes != tc.wakes {
				t.Fatalf("recurring notice = %+v; want one note to the Lead with wakes %v", sent, tc.wakes)
			}
		})
	}
}

func TestSyncPatrolNoticesResolveAndRecurAtLead(t *testing.T) {
	root, seed, base := initPatrolLeadFixture(t)
	active := []store.PatrolNoticeInput{{
		EpisodeKey: "patrol:local:worker-fixture/leftover_tab", Machine: "local", Kind: "leftover_tab", Subject: "worker-fixture", Body: "fixture finding",
	}}
	if sent := syncEpisodeAt(t, root, seed, base, "patrol:", active); len(sent) != 1 || sent[0].To != "lead-fixture" {
		t.Fatalf("initial notice = %+v; want a Lead notice", sent)
	}
	if sent := syncEpisodeAt(t, root, seed, base.Add(time.Minute), "patrol:", nil); len(sent) != 0 {
		t.Fatalf("resolved episode sent notices: %+v", sent)
	}
	if sent := syncEpisodeAt(t, root, seed, base.Add(2*time.Minute), "patrol:", active); len(sent) != 1 || sent[0].To != "lead-fixture" || sent[0].Wakes {
		t.Fatalf("reopened episode notice = %+v; want a new quiet Lead notice", sent)
	}
	got := storetest.Rows(t, root, `SELECT recipient || '|' || wakes FROM messages WHERE sender='patrol' ORDER BY seq`)
	if !slices.Equal(got, []string{"lead-fixture|0", "lead-fixture|0"}) {
		t.Fatalf("notice recipients after recurrence = %v", got)
	}
}

func TestSyncPatrolNoticesEscalatesWhenRoutingStopsQualifying(t *testing.T) {
	for _, tc := range []struct {
		name, change, kind string
	}{
		{name: "Lead collected", change: "lead", kind: "leftover_tab"},
		{name: "Worker collected", change: "worker", kind: "leftover_tab"},
		{name: "parent changed to Meta", change: "parent", kind: "leftover_tab"},
		{name: "past due, Lead collected", change: "lead", kind: "past_due"},
		{name: "past due, Worker collected", change: "worker", kind: "past_due"},
		{name: "past due, parent changed to Meta", change: "parent", kind: "past_due"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, seed, base := initPatrolLeadFixture(t)
			active := []store.PatrolNoticeInput{{
				EpisodeKey: "patrol:local:worker-fixture/" + tc.kind, Machine: "local", Kind: tc.kind, Subject: "worker-fixture", Body: "fixture finding",
			}}
			if sent := syncEpisodeAt(t, root, seed, base, "patrol:", active); len(sent) != 1 || sent[0].To != "lead-fixture" {
				t.Fatalf("initial notice = %+v; want a Lead notice", sent)
			}
			if err := store.Write(context.Background(), root, seed, base.Add(time.Minute), func(tx *store.Tx) error {
				switch tc.change {
				case "lead":
					_, err := tx.CollectRole("lead-fixture", false, true)
					return err
				case "worker":
					_, err := tx.CollectRole("worker-fixture", false, true)
					return err
				default:
					_, err := tx.MoveRole("worker-fixture", "", "", "", store.Meta)
					return err
				}
			}); err != nil {
				t.Fatal(err)
			}
			if sent := syncEpisodeAt(t, root, seed, base.Add(2*time.Minute), "patrol:", active); len(sent) != 1 || sent[0].To != store.Meta || !sent[0].Wakes {
				t.Fatalf("notice after relationship change = %+v; want immediate waking note to Meta", sent)
			}
		})
	}
}

func TestPatrolCannotWakeAWorker(t *testing.T) {
	root, seed, base := initPatrolLeadFixture(t)
	err := store.Write(context.Background(), root, seed, base, func(tx *store.Tx) error {
		_, err := tx.Send(store.Message{From: store.Patrol, To: "worker-fixture", Kind: store.KindNote, Body: "x", Wakes: true}, store.Patrol)
		return err
	})
	if err == nil {
		t.Fatal("patrol woke a Worker")
	}
}

func TestSyncPatrolNoticesKeepsOtherEpisodesOnMeta(t *testing.T) {
	ctx, root := context.Background(), evalTempDir(t)
	seed := store.Seed{Target: "solo", MachineID: "local"}
	base := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	if _, err := store.Init(ctx, root, seed, base); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, root, seed, base, func(tx *store.Tx) error {
		if _, err := tx.RegisterRole(store.RoleRecord{Role: "lead-fixture", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local"}); err != nil {
			return err
		}
		for _, role := range []store.RoleRecord{
			{Role: "worker-meta", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local"},
			{Role: "worker-fixture", ParentRole: "lead-fixture", Tier: store.TierWorker, Machine: "local"},
		} {
			if _, err := tx.RegisterRole(role); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	active := []store.PatrolNoticeInput{
		{EpisodeKey: "patrol:local:worker-meta/blocked", Machine: "local", Kind: "blocked", Subject: "worker-meta", Body: "meta worker"},
		{EpisodeKey: "patrol:local:lead-fixture/blocked", Machine: "local", Kind: "blocked", Subject: "lead-fixture", Body: "Lead finding"},
		{EpisodeKey: "patrol:local:worker-fixture/api_error", Machine: "local", Kind: "api_error", Subject: "worker-fixture", Body: "other kind"},
		{EpisodeKey: "patrol:gpu-cedar:worker-fixture/leftover_tab", Machine: "gpu-cedar", Kind: "leftover_tab", Subject: "worker-fixture", Body: "remote finding"},
		{EpisodeKey: "patrol:local:lead-fixture/past_due", Machine: "local", Kind: "past_due", Subject: "lead-fixture", Body: "Lead past due"},
		{EpisodeKey: "patrol:gpu-cedar:worker-fixture/past_due", Machine: "gpu-cedar", Kind: "past_due", Subject: "worker-fixture", Body: "remote past due"},
	}
	if sent := syncEpisodeAt(t, root, seed, base, "patrol:", active); len(sent) != len(active) {
		t.Fatalf("initial notices = %+v; want %d Meta notices", sent, len(active))
	} else {
		for _, msg := range sent {
			if msg.To != store.Meta || !msg.Wakes {
				t.Fatalf("unexpected immediate route: %+v", msg)
			}
		}
	}
	if err := store.Write(ctx, root, seed, base.Add(time.Minute), func(tx *store.Tx) error {
		_, err := tx.MoveRole("worker-meta", "", "", "", "lead-fixture")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if sent := syncEpisodeAt(t, root, seed, base.Add(90*time.Minute), "patrol:", active); len(sent) != 0 {
		t.Fatalf("already Meta-notified episodes repeated: %+v", sent)
	}
}

func syncEpisodeAt(t *testing.T, root string, seed store.Seed, at time.Time, prefix string, active []store.PatrolNoticeInput) []store.Message {
	t.Helper()
	var sent []store.Message
	if err := store.Write(context.Background(), root, seed, at, func(tx *store.Tx) error {
		var err error
		sent, err = tx.SyncPatrolNotices(prefix, active, nil)
		return err
	}); err != nil {
		t.Fatalf("sync notices at %s: %v", at, err)
	}
	return sent
}

func initPatrolLeadFixture(t *testing.T) (string, store.Seed, time.Time) {
	t.Helper()
	ctx, root := context.Background(), evalTempDir(t)
	seed := store.Seed{Target: "solo", MachineID: "local"}
	base := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	if _, err := store.Init(ctx, root, seed, base); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, root, seed, base, func(tx *store.Tx) error {
		if _, err := tx.RegisterRole(store.RoleRecord{Role: "lead-fixture", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local"}); err != nil {
			return err
		}
		_, err := tx.RegisterRole(store.RoleRecord{Role: "worker-fixture", ParentRole: "lead-fixture", Tier: store.TierWorker, Machine: "local"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return root, seed, base
}
