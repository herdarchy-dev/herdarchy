package cli

import (
	"path/filepath"
	"strings"
)

func canonicalPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	abs, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return filepath.Clean(path)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(abs)
}

func repoKeyIdentity(key string) string {
	return canonicalPath(key)
}

func repoPathIdentities(repoRoot, checkoutPath string) []string {
	seen := map[string]bool{}
	var paths []string
	for _, path := range []string{repoRoot, checkoutPath} {
		if key := canonicalPath(path); key != "" && !seen[key] {
			seen[key] = true
			paths = append(paths, key)
		}
	}
	return paths
}

func pathWithin(root, path string) bool {
	root, path = canonicalPath(root), canonicalPath(path)
	if root == "" || path == "" {
		return false
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
