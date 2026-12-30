package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/safefs"
)

const profileCooldownFile = "profile-cooldowns.json"

type profileCooldown struct {
	Until  time.Time `json:"until"`
	Reason string    `json:"reason,omitempty"`
}

func readProfileCooldowns(root string, now time.Time) (map[string]profileCooldown, error) {
	path := filepath.Join(root, profileCooldownFile)
	if err := safefs.NoSymlinks(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return map[string]profileCooldown{}, nil
		}
		return nil, err
	}
	if err := safefs.PrivateDir(root); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if err := safefs.Owned(path, info, false, 0o077); err != nil {
		return nil, err
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		return nil, fmt.Errorf("%s: expected mode 0600, got %04o", path, mode)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	entries := map[string]profileCooldown{}
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("%s: decode cooldowns: %w", path, err)
	}
	if entries == nil {
		entries = map[string]profileCooldown{}
	}
	if pruneProfileCooldowns(entries, now) {
		if err := writeProfileCooldowns(root, entries, now); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

func writeProfileCooldowns(root string, entries map[string]profileCooldown, now time.Time) error {
	pruneProfileCooldowns(entries, now)
	if err := safefs.PrivateDir(root); err != nil {
		return err
	}
	data, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	return safefs.WritePrivateFile(filepath.Join(root, profileCooldownFile), ".profile-cooldowns-*.tmp", append(data, '\n'))
}

func updateProfileCooldown(root, name string, entry *profileCooldown, now time.Time) error {
	entries, err := readProfileCooldowns(root, now)
	if err != nil {
		return err
	}
	if entry == nil {
		delete(entries, name)
	} else {
		entries[name] = *entry
	}
	return writeProfileCooldowns(root, entries, now)
}

func pruneProfileCooldowns(entries map[string]profileCooldown, now time.Time) bool {
	changed := false
	for name, entry := range entries {
		if !entry.Until.After(now) {
			delete(entries, name)
			changed = true
		}
	}
	return changed
}
