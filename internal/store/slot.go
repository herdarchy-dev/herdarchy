package store

import (
	"fmt"
	"strconv"
	"strings"
)

type slotCandidate struct {
	id        string
	providers []string
}

// EvaluateSlots releases FIFO-eligible asks only when all their slot caps have room.
func (t *Tx) EvaluateSlots(actor string, profileCaps map[string]int) error {
	overrides, err := t.ActivePolicyOverrides(t.now)
	if err != nil {
		return err
	}
	limits := make(map[string]string, len(overrides))
	for _, override := range overrides {
		limits[override.Key] = override.Value
	}
	rows, err := t.tx.QueryContext(t.ctx, `SELECT m.message_id,group_concat(e.provider_ref,char(10)) FROM messages m
		JOIN dep_edges e ON e.consumer_ref='ask:'||m.message_id WHERE m.kind='ask' AND m.state='waiting'
		AND e.provider_kind='slot' AND e.state='pending' AND NOT EXISTS (SELECT 1 FROM dep_edges other
		WHERE other.consumer_ref=e.consumer_ref AND other.provider_kind<>'slot' AND other.state<>'satisfied')
		GROUP BY m.message_id,m.seq ORDER BY m.seq`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var candidates []slotCandidate
	for rows.Next() {
		var id, providers string
		if err := rows.Scan(&id, &providers); err != nil {
			return err
		}
		candidates = append(candidates, slotCandidate{id, strings.Split(providers, "\n")})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Negative availability is unlimited. Sent asks reserve capacity across transactions.
	available := make(map[string]int)
	for _, candidate := range candidates {
		eligible := true
		for _, ref := range candidate.providers {
			if _, ok := available[ref]; !ok {
				slot, err := ParseDepRef(ref)
				if err != nil {
					return err
				}
				profile := strings.HasPrefix(slot.Value, "profile:")
				key := strings.TrimPrefix(slot.Value, "profile:")
				limit, bounded := 0, false
				if profile {
					limit, bounded = profileCaps[key]
				}
				if value, ok := limits[OverrideMaxConcurrentPrefix+slot.Value]; ok {
					limit, err = strconv.Atoi(value)
					if err != nil {
						return &Error{Code: CodeCorrupt, Err: fmt.Errorf("invalid stored concurrency limit %q", OverrideMaxConcurrentPrefix+slot.Value)}
					}
					bounded = true
				}
				if !bounded {
					available[ref] = -1
				} else {
					var active int
					if profile {
						active, err = t.ActiveLocalRoleCountBySpawnProfile(key)
					} else {
						active, err = t.ActiveLocalWorkerCountByKind(key)
					}
					if err != nil {
						return err
					}
					var sent int
					if err := t.tx.QueryRowContext(t.ctx, `SELECT count(*) FROM messages m JOIN dep_edges e
						ON e.consumer_ref='ask:'||m.message_id AND e.provider_kind='slot' AND e.provider_ref=?
						AND e.state='satisfied' WHERE m.kind='ask' AND m.state='sent'`, ref).Scan(&sent); err != nil {
						return err
					}
					available[ref] = max(0, limit-active-sent)
				}
			}
			if available[ref] == 0 {
				eligible = false
				break
			}
		}
		if !eligible {
			continue
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE dep_edges SET state='satisfied',updated_at=? WHERE consumer_ref=?
			AND provider_kind='slot' AND state='pending'`, Stamp(t.now), "ask:"+candidate.id); err != nil {
			return err
		}
		if err := t.evaluateConsumer(candidate.id, actor, ""); err != nil {
			return err
		}
		for _, ref := range candidate.providers {
			available[ref]--
		}
	}
	return nil
}
