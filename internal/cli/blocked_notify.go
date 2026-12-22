package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/safefs"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

type blockedNotifyEntry struct {
	PaneID     string    `json:"pane_id"`
	Seq        int64     `json:"seq"`
	NotifiedAt time.Time `json:"notified_at"`
}

func notifyBlockedRolesBestEffort(ctx context.Context, env Env) {
	d, f := loadDeployment(env)
	if f != nil {
		return
	}
	agents, err := (herdr.Client{Runner: env.Runner}).AgentList(ctx)
	if err != nil {
		return
	}
	notifyBlockedRolesForAgentsBestEffort(ctx, env, d, agents, true)
}

func notifyBlockedRolesForAgentsBestEffort(ctx context.Context, env Env, d deployment, agents []herdr.Agent, nudgeParent bool) {
	client := herdr.Client{Runner: env.Runner}
	var roles []store.RoleRecord
	err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		var err error
		roles, err = s.Roles()
		return err
	})
	if err != nil {
		return
	}
	cachePath, err := xdg.CacheDir(env.Getenv)
	if err != nil || safefs.PrivateDir(cachePath) != nil {
		return
	}
	cachePath = filepath.Join(cachePath, "blocked-notify.json")
	wakeTargets := map[string]bool{}
	_ = withBlockedNotifyLock(cachePath, func(cache map[string]blockedNotifyEntry) error {
		changed := false
		for _, r := range roles {
			if r.State != store.RoleActive || r.Role == store.Meta || r.ParentRole == "" {
				continue
			}
			i := slices.IndexFunc(agents, func(a herdr.Agent) bool { return a.Name == r.Role || r.PaneID != "" && a.PaneID == r.PaneID })
			if i < 0 {
				continue
			}
			a := agents[i]
			if a.Status != string(herdr.Blocked) {
				if _, exists := cache[r.Role]; exists {
					delete(cache, r.Role)
					changed = true
				}
				continue
			} else if a.PaneID == "" {
				continue
			}
			seq := a.StateChangeSeq
			if seq == 0 {
				seq = a.Revision
			}
			if old, exists := cache[r.Role]; exists && old.PaneID == a.PaneID && old.Seq == seq {
				continue
			}

			tail, readErr := client.PaneReadVisibleTail(ctx, a.PaneID)
			if readErr != nil {
				tail = "(pane output unavailable)"
			} else {
				tail = boundedBlockedPaneTail(tail)
			}
			now := env.Now()
			sent := false
			err := store.Write(ctx, d.root, d.seed(), now, func(tx *store.Tx) error {
				current, exists, err := tx.Role(r.Role)
				if err != nil {
					return err
				}
				if !exists || current.State != store.RoleActive || current.ParentRole != r.ParentRole ||
					(r.PaneID != "" && current.PaneID != r.PaneID) {
					return nil
				}
				var re *string
				taskID := ""
				openAsks, err := tx.OpenAsksForRole(current.Role)
				if err != nil {
					return err
				}
				for i := len(openAsks) - 1; i >= 0; i-- {
					if openAsks[i].From == current.ParentRole {
						id := openAsks[i].ID
						re, taskID = &id, openAsks[i].TaskID
						break
					}
				}
				due := now.Add(15 * time.Minute)
				body := "BLOCKED: role " + current.Role + " (pane " + a.PaneID + ", agent " + a.Agent + ") is waiting for input.\n\nVisible pane output:\n" + tail
				if _, err = tx.Send(store.Message{From: current.Role, To: current.ParentRole, Kind: store.KindAsk, Re: re, TaskID: taskID, Body: body, Wakes: true, Due: &due}, "blocked_notify"); err != nil {
					return err
				}
				_, err = tx.RecordEnforcerEvent(store.EnforcerEvent{Enforcer: "blocked_notify", Role: current.Role, Decision: "ok", Detail: "notified " + current.ParentRole})
				sent = err == nil
				return err
			})
			if err != nil || !sent {
				continue
			}
			cache[r.Role] = blockedNotifyEntry{PaneID: a.PaneID, Seq: seq, NotifiedAt: now.UTC()}
			changed = true
			wakeTargets[r.ParentRole] = true
		}
		if changed {
			data, _ := json.Marshal(cache)
			return safefs.WritePrivateFile(cachePath, ".blocked-notify-*.tmp", data)
		}
		return nil
	})
	if nudgeParent {
		wakeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		nudgeWaiting(wakeCtx, env, d.root, d.seed(), agents, wakeTargets)
	}
}

func boundedBlockedPaneTail(raw string) string {
	text := strings.TrimSpace(patrol.StripANSI(raw))
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' {
			return ' '
		}
		return r
	}, text)
	runes := []rune(text)
	if len(runes) > 600 {
		text = "…" + string(runes[len(runes)-599:])
	}
	return text
}

func withBlockedNotifyLock(path string, fn func(map[string]blockedNotifyEntry) error) error {
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	cache := map[string]blockedNotifyEntry{}
	data, _ := os.ReadFile(path)
	if json.Unmarshal(data, &cache) != nil || cache == nil {
		cache = map[string]blockedNotifyEntry{}
	}
	return fn(cache)
}
