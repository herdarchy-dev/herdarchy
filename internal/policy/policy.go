// Package policy holds the rules for role names, tiers and placement.
//
// Every function here is pure: it reads only its arguments and never calls
// herdr, git or the file system.
package policy

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Tiers, [hierarchy] modes, the longest role name herdr accepts, and the
// longest project slug, so that "lead-<project>" fits in MaxNameLen.
const (
	TierMeta      = "meta"
	TierLead      = "lead"
	TierWorker    = "worker"
	ModeWarn      = "warn"
	ModeEnforce   = "enforce"
	MaxNameLen    = 32
	MaxProjectLen = MaxNameLen - len("lead-")
)

var (
	nameGrammar   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	engineGrammar = regexp.MustCompile(`^[a-z][a-z0-9]*$`)
	projectChar   = regexp.MustCompile(`[^a-z0-9-]`)
)

// ValidName returns an error that gives the reason when name is not a role
// name herdr accepts.
func ValidName(name string) error {
	if len(name) > MaxNameLen {
		return fmt.Errorf("name %q is %d characters; the limit is %d", name, len(name), MaxNameLen)
	}
	if !nameGrammar.MatchString(name) {
		return fmt.Errorf("name %q does not match [a-z][a-z0-9_-]{0,31}", name)
	}
	return nil
}

// Project returns the project slug. A non-empty override wins and must
// already be a slug. Otherwise the slug comes from the repository name in
// originURL (https, ssh or scp-style), or from the base name of dir when
// there is no origin: lowercased, with characters outside [a-z0-9-] turned
// into '-', and cut to MaxProjectLen.
func Project(override, originURL, dir string) (string, error) {
	if override != "" {
		return override, validProject(override)
	}
	base := ""
	if origin := strings.TrimRight(strings.TrimSpace(originURL), "/"); origin != "" {
		base = origin[strings.LastIndexAny(origin, "/:")+1:]
		base = strings.TrimSuffix(base, ".git")
	} else if dir != "" {
		base = filepath.Base(filepath.Clean(dir))
	}
	slug := projectChar.ReplaceAllString(strings.ToLower(base), "-")
	if len(slug) > MaxProjectLen {
		slug = slug[:MaxProjectLen]
	}
	if strings.Trim(slug, "-") == "" {
		return "", fmt.Errorf("cannot derive a project from origin %q or directory %q: pass --project", originURL, dir)
	}
	return slug, nil
}

// validProject refuses a project that is not a slug of [a-z0-9-].
func validProject(project string) error {
	if len(project) > MaxProjectLen || projectChar.MatchString(project) || strings.Trim(project, "-") == "" {
		return fmt.Errorf("project %q must be 1 to %d characters of [a-z0-9-]", project, MaxProjectLen)
	}
	return nil
}

// LeadName returns "lead-<project>".
func LeadName(project string) (string, error) {
	if project == "" {
		return "", errors.New("project must not be empty")
	}
	name := "lead-" + project
	return name, ValidName(name)
}

// WorkerName returns "worker-<engine>-<task>". The engine must be one of the
// engine names in engines (model pattern -> engine name).
func WorkerName(engine, task string, engines map[string]string) (string, error) {
	known := slices.Compact(slices.Sorted(maps.Values(engines)))
	if engine == "" || !slices.Contains(known, engine) {
		return "", fmt.Errorf("engine %q is not in [naming.engines]; known: %s", engine, strings.Join(known, ", "))
	}
	if task == "" {
		return "", errors.New("task must not be empty")
	}
	name := "worker-" + engine + "-" + task
	return name, ValidName(name)
}

// Engine returns the engine name for model from engines, whose keys are
// exact model names or path.Match globs such as "gemini-4-neon-*". It
// refuses a model that matches no pattern, or patterns that disagree.
func Engine(model string, engines map[string]string) (string, error) {
	found := ""
	for pattern, engine := range engines {
		if ok, _ := path.Match(pattern, model); ok && engine != found {
			if found != "" {
				return "", fmt.Errorf("model %q matches patterns for engines %q and %q in [naming.engines]", model, found, engine)
			}
			found = engine
		}
	}
	if found == "" {
		return "", fmt.Errorf("model %q matches no pattern in [naming.engines]: pass --engine", model)
	}
	return found, nil
}

// ValidEngines returns an error unless every key of engines is a valid
// glob and every value is an engine name of [a-z][a-z0-9]*.
func ValidEngines(engines map[string]string) error {
	for _, pattern := range slices.Sorted(maps.Keys(engines)) {
		if _, err := path.Match(pattern, ""); pattern == "" || err != nil {
			return fmt.Errorf("naming.engines: %q is not a valid model pattern", pattern)
		}
		if engine := engines[pattern]; !engineGrammar.MatchString(engine) {
			return fmt.Errorf("naming.engines.%q: engine %q must match [a-z][a-z0-9]*", pattern, engine)
		}
	}
	return nil
}

// ValidMode returns an error unless mode is ModeWarn or ModeEnforce.
func ValidMode(mode string) error {
	if mode != ModeWarn && mode != ModeEnforce {
		return fmt.Errorf("hierarchy.mode must be %q or %q, got %q", ModeWarn, ModeEnforce, mode)
	}
	return nil
}
