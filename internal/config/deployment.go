package config

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// deploymentKeys are the tables accepted only in private.toml.
var deploymentKeys = []string{"deployment", "targets"}

// Deployment selects the local target of this host.
type Deployment struct {
	// LocalTarget is the key of the active entry in Targets.
	LocalTarget string `toml:"local_target"`
}

// Target is a local enrollment target.
type Target struct {
	// MachineID is the stable enrolled machine name, or "local" for a
	// standalone host.
	MachineID string `toml:"machine_id"`
	// StateRoot, when set, is the absolute directory that holds the store.
	// Unset means the default state directory.
	StateRoot string `toml:"state_root"`
}

// ErrNoDeployment reports that private.toml has no deployment table.
var ErrNoDeployment = errors.New(PrivateFile + " has no [deployment] table")

// ErrNoPrivateFile reports that private.toml does not exist.
var ErrNoPrivateFile = errors.New("no such file")

// Local is the active local target.
type Local struct {
	// Target is the key of the target in Targets.
	Target    string
	MachineID string
	// StateRoot is the cleaned absolute state root, or "" for the default.
	StateRoot string
}

// LocalTarget returns the target that deployment.local_target selects.
func (c Config) LocalTarget() (Local, error) {
	if c.Deployment == nil {
		return Local{}, ErrNoDeployment
	}
	name := c.Deployment.LocalTarget
	t := c.Targets[name]
	local := Local{Target: name, MachineID: t.MachineID}
	if t.StateRoot != "" {
		local.StateRoot = filepath.Clean(t.StateRoot)
	}
	return local, nil
}

// validateDeployment checks the deployment tables. Messages name keys, never
// values.
func (c Config) validateDeployment() error {
	if c.Deployment != nil {
		if c.Deployment.LocalTarget == "" {
			return errors.New("deployment.local_target is required")
		}
		if _, ok := c.Targets[c.Deployment.LocalTarget]; !ok {
			return errors.New("deployment.local_target names no entry of targets")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Targets)) {
		t := c.Targets[name]
		key := "targets." + quoteKey(name)
		if strings.TrimSpace(name) == "" {
			return errors.New("targets has an entry with an empty name")
		}
		if strings.TrimSpace(t.MachineID) == "" {
			return fmt.Errorf("%s.machine_id is required", key)
		}
		if t.StateRoot != "" && !filepath.IsAbs(t.StateRoot) {
			return fmt.Errorf("%s.state_root must be an absolute path", key)
		}
	}
	return nil
}

var bareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// quoteKey writes name as a TOML key.
func quoteKey(name string) string {
	if bareKey.MatchString(name) {
		return name
	}
	return fmt.Sprintf("%q", name)
}
