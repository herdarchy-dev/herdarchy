package config

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// deploymentKeys are the tables accepted only in private.toml.
var deploymentKeys = []string{"deployment", "targets", "peer_routes"}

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
	// ExpectedPeerRoutes are the keys of the PeerRoutes this target expects
	// evidence from.
	ExpectedPeerRoutes []string `toml:"expected_peer_routes"`
}

// PeerRoute is an expected source of evidence on another machine.
type PeerRoute struct {
	MachineID string   `toml:"machine_id"`
	StoreID   string   `toml:"store_id"`
	Coverage  []string `toml:"coverage"`
}

// CoverageKinds are the values a peer route's coverage may list.
var CoverageKinds = []string{"inventory", "reports", "observations"}

// ErrNoDeployment reports that private.toml has no deployment table.
var ErrNoDeployment = errors.New(PrivateFile + " has no [deployment] table")

// ErrNoPrivateFile reports that private.toml does not exist.
var ErrNoPrivateFile = errors.New("no such file")

// Local is the active local target with its expected peer routes.
type Local struct {
	// Target is the key of the target in Targets.
	Target    string
	MachineID string
	// StateRoot is the cleaned absolute state root, or "" for the default.
	StateRoot string
	// Routes are the expected peer routes, ordered by ID.
	Routes []Route
}

// Route is one expected peer route of the local target.
type Route struct {
	ID        string
	MachineID string
	StoreID   string
	// Coverage is ordered as in CoverageKinds.
	Coverage []string
}

// SortCoverage returns a copy of kinds ordered by CoverageKinds.
func SortCoverage(kinds []string) []string {
	out := slices.Clone(kinds)
	slices.SortFunc(out, func(a, b string) int {
		return slices.Index(CoverageKinds, a) - slices.Index(CoverageKinds, b)
	})
	return out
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
	for _, id := range slices.Sorted(slices.Values(t.ExpectedPeerRoutes)) {
		r := c.PeerRoutes[id]
		local.Routes = append(local.Routes, Route{
			ID:        id,
			MachineID: r.MachineID,
			StoreID:   r.StoreID,
			Coverage:  SortCoverage(r.Coverage),
		})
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
		seen := map[string]bool{}
		for _, id := range t.ExpectedPeerRoutes {
			route, ok := c.PeerRoutes[id]
			switch {
			case strings.TrimSpace(id) == "":
				return fmt.Errorf("%s.expected_peer_routes lists an empty route ID", key)
			case seen[id]:
				return fmt.Errorf("%s.expected_peer_routes lists peer_routes.%s twice", key, quoteKey(id))
			case !ok:
				return fmt.Errorf("%s.expected_peer_routes names no entry of peer_routes", key)
			case route.MachineID == t.MachineID:
				return fmt.Errorf(
					"%s.expected_peer_routes: peer_routes.%s routes to the target's own machine",
					key, quoteKey(id))
			}
			seen[id] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.PeerRoutes)) {
		r := c.PeerRoutes[name]
		key := "peer_routes." + quoteKey(name)
		if strings.TrimSpace(name) == "" {
			return errors.New("peer_routes has an entry with an empty route ID")
		}
		if strings.TrimSpace(r.MachineID) == "" {
			return fmt.Errorf("%s.machine_id is required", key)
		}
		if id, err := uuid.Parse(r.StoreID); err != nil || id.String() != r.StoreID {
			return fmt.Errorf("%s.store_id must be a canonical UUID", key)
		}
		if len(r.Coverage) == 0 {
			return fmt.Errorf("%s.coverage must not be empty", key)
		}
		seen := map[string]bool{}
		for _, kind := range r.Coverage {
			if !slices.Contains(CoverageKinds, kind) {
				return fmt.Errorf("%s.coverage accepts only %s", key, strings.Join(CoverageKinds, ", "))
			}
			if seen[kind] {
				return fmt.Errorf("%s.coverage lists a kind twice", key)
			}
			seen[kind] = true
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
