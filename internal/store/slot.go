package store

import (
	"fmt"
	"strconv"
	"strings"
)

// EvaluateSlots releases the oldest eligible asks up to each effective cap.
func (t *Tx) EvaluateSlots(staticProfiles map[string]int, actor string) error {
	overrides, err := t.ActivePolicyOverrides(t.now)
	if err != nil {
		return err
	}
	limits := make(map[string]string, len(overrides))
	for _, override := range overrides {
		limits[override.Key] = override.Value
	}
	rows, err := t.tx.QueryContext(t.ctx, `SELECT DISTINCT provider_ref FROM dep_edges WHERE provider_kind='slot' AND state='pending' ORDER BY provider_ref`)
	if err != nil {
		return err
	}
	var slots []DepRef
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			rows.Close()
			return err
		}
		slot, err := ParseDepRef(ref)
		if err != nil {
			rows.Close()
			return err
		}
		slots = append(slots, slot)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, slot := range slots {
		key := strings.TrimPrefix(slot.Value, "profile:")
		count := t.ActiveLocalWorkerCountByKind
		var static *int
		if strings.HasPrefix(slot.Value, "profile:") {
			staticValue, ok := staticProfiles[key]
			if ok {
				static = &staticValue
			}
			count = t.ActiveLocalRoleCountBySpawnProfile
		} else {
			key = slot.Value
		}
		var cap *int
		overrideKey := OverrideMaxConcurrentPrefix + key
		if strings.HasPrefix(slot.Value, "profile:") {
			overrideKey = OverrideMaxConcurrentPrefix + slot.Value
		}
		if value, ok := limits[overrideKey]; ok {
			limit, err := strconv.Atoi(value)
			if err != nil {
				return &Error{Code: CodeCorrupt, Err: fmt.Errorf("invalid stored concurrency limit %q", overrideKey)}
			}
			cap = &limit
		} else {
			cap = static
		}
		if cap != nil && *cap == 0 {
			continue
		}
		active, err := count(key)
		if err != nil {
			return err
		}
		available := -1
		if cap != nil {
			available = *cap - active
			if available <= 0 {
				continue
			}
		}
		candidates, err := t.tx.QueryContext(t.ctx, `SELECT m.message_id FROM messages m
			JOIN dep_edges e ON e.consumer_ref='ask:'||m.message_id AND e.provider_ref=? AND e.state='pending'
			WHERE m.kind='ask' AND m.state='waiting'
			AND NOT EXISTS (SELECT 1 FROM dep_edges other WHERE other.consumer_ref=e.consumer_ref
				AND other.provider_kind<>'slot' AND other.state<>'satisfied')
			ORDER BY m.seq ASC`, slot.String())
		if err != nil {
			return err
		}
		var ids []string
		for candidates.Next() {
			var id string
			if err := candidates.Scan(&id); err != nil {
				candidates.Close()
				return err
			}
			ids = append(ids, id)
		}
		if err := candidates.Err(); err != nil {
			candidates.Close()
			return err
		}
		if err := candidates.Close(); err != nil {
			return err
		}
		for i, id := range ids {
			if available >= 0 && i >= available {
				break
			}
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE dep_edges SET state='satisfied',updated_at=?
				WHERE consumer_ref=? AND provider_ref=? AND state='pending'`, Stamp(t.now), "ask:"+id, slot.String()); err != nil {
				return err
			}
			if err := t.evaluateConsumer(id, actor, ""); err != nil {
				return err
			}
		}
	}
	return nil
}
