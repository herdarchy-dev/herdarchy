package patrol

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/mod/semver"
)

// codexPluginID is "<plugin>@<marketplace>" as Codex names the herdarchy
// hooks plugin; its cache lives at plugins/cache/<marketplace>/<plugin>.
const codexPluginID = "herdarchy@herdarchy"

// codexActivePluginRoot returns the installed plugin version directory Codex
// loads: "local" when present, otherwise the highest version; "" when none.
func codexActivePluginRoot(cfgDir string) string {
	name, marketplace, _ := strings.Cut(codexPluginID, "@")
	base := filepath.Join(cfgDir, "plugins", "cache", marketplace, name)
	entries, err := os.ReadDir(base)
	if err != nil {
		return ""
	}
	var versions []string
	for _, e := range entries {
		if e.IsDir() {
			versions = append(versions, e.Name())
		}
	}
	if len(versions) == 0 {
		return ""
	}
	if slices.Contains(versions, "local") {
		return filepath.Join(base, "local")
	}
	slices.SortFunc(versions, func(a, b string) int {
		va, vb := "v"+a, "v"+b
		if semver.IsValid(va) && semver.IsValid(vb) {
			return semver.Compare(va, vb)
		}
		return strings.Compare(a, b)
	})
	return filepath.Join(base, versions[len(versions)-1])
}

// codexPluginContentHash reproduces the content fingerprint Codex binds plugin
// hook approval to (codex-rs/hooks/src/engine/plugin_fingerprint.rs): a
// depth-first walk in name order hashing each relative path, its kind, and
// for files the size and bytes.
func codexPluginContentHash(root string) (string, error) {
	h := sha256.New()
	h.Write([]byte("codex-plugin-bundle-v1"))
	writeLen := func(v uint64) { h.Write(binary.LittleEndian.AppendUint64(nil, v)) }
	pending := []string{root}
	for len(pending) > 0 {
		path := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		rel := strings.TrimPrefix(strings.TrimPrefix(path, root), string(filepath.Separator))
		if name := filepath.Base(rel); rel != "" && (name == "__pycache__" || name == ".venv" ||
			strings.HasSuffix(name, ".pyc") || strings.HasSuffix(name, ".egg-info")) {
			continue
		}
		writeLen(uint64(len(rel)))
		h.Write([]byte(rel))
		info, err := os.Lstat(path)
		if err != nil {
			return "", err
		}
		switch {
		case info.IsDir():
			h.Write([]byte("directory"))
			entries, err := os.ReadDir(path) // sorted by name
			if err != nil {
				return "", err
			}
			for i := len(entries) - 1; i >= 0; i-- {
				pending = append(pending, filepath.Join(path, entries[i].Name()))
			}
		case info.Mode().IsRegular():
			h.Write([]byte("file"))
			writeLen(uint64(info.Size()))
			f, err := os.Open(path)
			if err != nil {
				return "", err
			}
			read, err := io.Copy(h, io.LimitReader(f, info.Size()+1))
			f.Close()
			if err != nil {
				return "", err
			}
			if read != info.Size() {
				return "", fmt.Errorf("plugin file changed while fingerprinting: %s", path)
			}
		default:
			return "", fmt.Errorf("unsupported plugin entry type: %s", path)
		}
	}
	return fmt.Sprintf("sha256:%x", h.Sum(nil)), nil
}

// codexPluginHookKeys derives the [hooks.state] keys Codex uses for the
// plugin's hooks from the manifest's hooks file under root:
// "<plugin>:<hooks file>:<snake_event>:<group>:<handler>".
func codexPluginHookKeys(root string) ([]string, error) {
	if root == "" {
		return nil, fmt.Errorf("plugin is not installed")
	}
	rawManifest, err := os.ReadFile(filepath.Join(root, ".codex-plugin", "plugin.json"))
	if err != nil {
		return nil, err
	}
	var manifest struct {
		Hooks string `json:"hooks"`
	}
	if err := json.Unmarshal(rawManifest, &manifest); err != nil {
		return nil, fmt.Errorf("parse plugin manifest: %w", err)
	}
	rel := strings.TrimPrefix(filepath.ToSlash(manifest.Hooks), "./")
	if rel == "" {
		return nil, fmt.Errorf("plugin manifest names no hooks file")
	}
	rawHooks, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return nil, err
	}
	var file struct {
		Hooks map[string][]struct {
			Hooks []json.RawMessage `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(rawHooks, &file); err != nil {
		return nil, fmt.Errorf("parse %s: %w", rel, err)
	}
	var keys []string
	for event, groups := range file.Hooks {
		for g, group := range groups {
			for i := range group.Hooks {
				keys = append(keys, fmt.Sprintf("%s:%s:%s:%d:%d", codexPluginID, rel, snakeCase(event), g, i))
			}
		}
	}
	slices.Sort(keys)
	return keys, nil
}

var upperRun = regexp.MustCompile(`(.)([A-Z])`)

func snakeCase(s string) string { return strings.ToLower(upperRun.ReplaceAllString(s, "${1}_$2")) }
