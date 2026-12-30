package spawntrust

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// Prepare adds only the trust state needed for a cwd covered by roots.
func Prepare(kind, cwd string, roots, args []string, home string) ([]string, error) {
	if len(roots) == 0 || cwd == "" {
		return args, nil
	}
	target, err := normalizePath(cwd, home)
	if err != nil {
		return nil, err
	}
	inside := false
	for _, root := range roots {
		resolved, err := normalizePath(root, home)
		if err != nil {
			return nil, fmt.Errorf("resolve trusted root: %w", err)
		}
		if contains(resolved, target) {
			inside = true
			break
		}
	}
	if !inside {
		return args, nil
	}
	switch kind {
	case "agy":
		return args, addAgyWorkspace(home, target)
	case "claude":
		return args, addClaudeProject(home, target)
	case "codex":
		key := "projects." + strconv.Quote(target) + ".trust_level"
		index := slices.Index(args, "--")
		if index < 0 {
			index = len(args)
		}
		return append(append(append([]string{}, args[:index]...), "-c", key+`="trusted"`), args[index:]...), nil
	default:
		return nil, fmt.Errorf("unsupported agent kind %q", kind)
	}
}

func normalizePath(path, home string) (string, error) {
	if path == "" || strings.ContainsRune(path, '\x00') {
		return "", errors.New("path is empty or contains NUL")
	}
	if path == "~" || strings.HasPrefix(path, "~"+string(filepath.Separator)) {
		if home == "" {
			return "", errors.New("HOME is empty")
		}
		path = filepath.Join(home, strings.TrimLeft(strings.TrimPrefix(path, "~"), string(filepath.Separator)))
	} else if strings.HasPrefix(path, "~") {
		return "", errors.New("only ~ and ~/ path expansion is supported")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	candidate := filepath.Clean(absolute)
	var missing []string
	for {
		resolved, resolveErr := filepath.EvalSymlinks(candidate)
		if resolveErr == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved), nil
		}
		_, statErr := os.Lstat(candidate)
		if statErr == nil || !errors.Is(statErr, fs.ErrNotExist) {
			return "", fmt.Errorf("resolve %q: %w", path, resolveErr)
		}
		parent := filepath.Dir(candidate)
		if parent == candidate {
			return "", fmt.Errorf("resolve %q: %w", path, resolveErr)
		}
		missing = append(missing, filepath.Base(candidate))
		candidate = parent
	}
}

func contains(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func addAgyWorkspace(home, cwd string) error {
	path, err := settingsPath(home, ".gemini", "antigravity-cli", "settings.json")
	if err != nil {
		return err
	}
	return updateJSON(path, func(root map[string]json.RawMessage) (bool, error) {
		var workspaces []string
		if raw, ok := root["trustedWorkspaces"]; ok {
			if err := json.Unmarshal(raw, &workspaces); err != nil {
				return false, fmt.Errorf("read trustedWorkspaces: %w", err)
			}
		}
		if slices.Contains(workspaces, cwd) {
			return false, nil
		}
		workspaces = append(workspaces, cwd)
		raw, _ := json.Marshal(workspaces)
		root["trustedWorkspaces"] = raw
		return true, nil
	})
}

func addClaudeProject(home, cwd string) error {
	path, err := settingsPath(home, ".claude.json")
	if err != nil {
		return err
	}
	return updateJSON(path, func(root map[string]json.RawMessage) (bool, error) {
		projects := make(map[string]json.RawMessage)
		if raw, ok := root["projects"]; ok {
			if err := json.Unmarshal(raw, &projects); err != nil {
				return false, fmt.Errorf("read projects: %w", err)
			}
		}
		if projects == nil {
			projects = make(map[string]json.RawMessage)
		}
		project := make(map[string]json.RawMessage)
		if raw, ok := projects[cwd]; ok {
			if err := json.Unmarshal(raw, &project); err != nil {
				return false, fmt.Errorf("read project trust: %w", err)
			}
		}
		if project == nil {
			project = make(map[string]json.RawMessage)
		}
		if accepted, ok := project["hasTrustDialogAccepted"]; ok && string(accepted) == "true" {
			return false, nil
		}
		project["hasTrustDialogAccepted"] = json.RawMessage("true")
		projects[cwd], _ = json.Marshal(project)
		root["projects"], _ = json.Marshal(projects)
		return true, nil
	})
}

func settingsPath(home string, parts ...string) (string, error) {
	if home == "" {
		return "", errors.New("HOME is empty")
	}
	return filepath.Join(append([]string{home}, parts...)...), nil
}

func updateJSON(path string, change func(map[string]json.RawMessage) (bool, error)) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	mode := fs.FileMode(0o600)
	root := make(map[string]json.RawMessage)
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("settings file %q is not a regular file", path)
		}
		mode = info.Mode().Perm()
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &root); err != nil {
			return fmt.Errorf("parse settings file %q: %w", path, err)
		}
		if root == nil {
			root = make(map[string]json.RawMessage)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	changed, err := change(root)
	if err != nil || !changed {
		return err
	}
	data, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	return atomicReplace(path, data, mode)
}

func atomicReplace(path string, data []byte, mode fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".spawn-trust-*")
	if err != nil {
		return err
	}
	defer func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }()
	if err = tmp.Chmod(mode); err != nil {
		return err
	}
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
