// Package xdg resolves the herdarchy directories under the XDG base directories.
package xdg

import (
	"fmt"
	"path/filepath"
)

// App is the directory name used under each base directory.
const App = "herdarchy"

// ConfigDir returns $XDG_CONFIG_HOME/herdarchy, or $HOME/.config/herdarchy
// when XDG_CONFIG_HOME is unset or not absolute.
func ConfigDir(getenv func(string) string) (string, error) {
	return dir(getenv, "XDG_CONFIG_HOME", ".config")
}

// StateDir returns $XDG_STATE_HOME/herdarchy, or $HOME/.local/state/herdarchy
// when XDG_STATE_HOME is unset or not absolute.
func StateDir(getenv func(string) string) (string, error) {
	return dir(getenv, "XDG_STATE_HOME", filepath.Join(".local", "state"))
}

// CacheDir returns $XDG_CACHE_HOME/herdarchy, or $HOME/.cache/herdarchy
// when XDG_CACHE_HOME is unset or not absolute.
func CacheDir(getenv func(string) string) (string, error) {
	return dir(getenv, "XDG_CACHE_HOME", ".cache")
}

func dir(getenv func(string) string, variable, fallback string) (string, error) {
	// The XDG spec says relative paths are invalid and must be ignored.
	if base := getenv(variable); filepath.IsAbs(base) {
		return filepath.Join(base, App), nil
	}
	home := getenv("HOME")
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("set %s or HOME to an absolute path", variable)
	}
	return filepath.Join(home, fallback, App), nil
}
