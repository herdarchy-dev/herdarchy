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
func (t *Tx) EvaluateSlots(staticProfiles map[string]int, actor string) error {
	overrides, err := t.ActivePolicyOverrides(t.now)
	if err != nil {
		return err
	}
	limits := make(map[string]string, len(overrides))
	for _, override := range overrides {
		limits[override.Key] = override.Value
	}
	rows, err := t.tx.QueryContext(t.ctx, `SELECT m.message_id,e.provider_ref
		FROM messages m JOIN dep_edges e ON e.consumer_ref='ask:'||m.message_id
		WHERE m.kind='ask' AND m.state='waiting' AND e.provider_kind='slot' AND e.state='pending'
		AND NOT EXISTS (SELECT 1 FROM dep_edges other WHERE other.consumer_ref=e.consumer_ref
			AND other.provider_kind<>'slot' AND other.state<>'satisfied')
		ORDER BY m.seq,e.provider_ref`)
	if err != nil {
		return err
	}
	var candidates []slotCandidate
	lastID := ""
	for rows.Next() {
		var id, provider string
		if err := rows.Scan(&id, &provider); err != nil {
			rows.Close()
			return err
		}
		if id != lastID {
			candidates = append(candidates, slotCandidate{id: id})
			lastID = id
		}
		candidates[len(candidates)-1].providers = append(candidates[len(candidates)-1].providers, provider)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}

	// Negative availability is unlimited; bounded capacity is consumed in this transaction.
	available := make(map[string]int)
	for _, candidate := range candidates {
		for _, ref := range candidate.providers {
			if _, ok := available[ref]; !ok {
				slot, err := ParseDepRef(ref)
				if err != nil {
					return err
				}
				key, profile := slot.Value, strings.HasPrefix(slot.Value, "profile:")
				var cap *int
				if profile {
					key = strings.TrimPrefix(slot.Value, "profile:")
					if value, ok := staticProfiles[key]; ok {
						cap = &value
					}
				}
				if value, ok := limits[OverrideMaxConcurrentPrefix+slot.Value]; ok {
					limit, err := strconv.Atoi(value)
					if err != nil {
						return &Error{Code: CodeCorrupt, Err: fmt.Errorf("invalid stored concurrency limit %q", OverrideMaxConcurrentPrefix+slot.Value)}
					}
					cap = &limit
				}
				if cap == nil {
					available[ref] = -1
					continue
				}
				count := t.ActiveLocalWorkerCountByKind
				if profile {
					count = t.ActiveLocalRoleCountBySpawnProfile
				}
				active, err := count(key)
				if err != nil {
					return err
				}
				available[ref] = max(0, *cap-active)
			}
		}
	}

	promoted := make([]bool, len(candidates))
	for {
		heads := make(map[string]int)
		eligible := make([]bool, len(candidates))
		for i, candidate := range candidates {
			if promoted[i] {
				continue
			}
			eligible[i] = true
			for _, ref := range candidate.providers {
				if available[ref] == 0 {
					eligible[i] = false
					break
				}
			}
			if eligible[i] {
				for _, ref := range candidate.providers {
					if _, exists := heads[ref]; !exists {
						heads[ref] = i
					}
				}
			}
		}
		progress := false
		for i, candidate := range candidates {
			if !eligible[i] {
				continue
			}
			ready := true
			for _, ref := range candidate.providers {
				if heads[ref] != i {
					ready = false
					break
				}
			}
			if !ready {
				continue
			}
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE dep_edges SET state='satisfied',updated_at=?
				WHERE consumer_ref=? AND provider_kind='slot' AND state='pending'`, Stamp(t.now), "ask:"+candidate.id); err != nil {
				return err
			}
			if err := t.evaluateConsumer(candidate.id, actor, ""); err != nil {
				return err
			}
			promoted[i], progress = true, true
			for _, ref := range candidate.providers {
				if available[ref] > 0 {
					available[ref]--
				}
			}
		}
		if !progress {
			return nil
		}
	}
}
