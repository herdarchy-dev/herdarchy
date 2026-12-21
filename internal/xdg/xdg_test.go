package xdg

import "testing"

func TestDirs(t *testing.T) {
	cases := []struct {
		name                                string
		env                                 map[string]string
		wantConfig, wantState, wantCache    string
		configFails, stateFails, cacheFails bool
	}{
		{
			name:       "xdg variables",
			env:        map[string]string{"XDG_CONFIG_HOME": "/xdg/config", "XDG_STATE_HOME": "/xdg/state", "XDG_CACHE_HOME": "/xdg/cache", "HOME": "/home/user"},
			wantConfig: "/xdg/config/herdarchy",
			wantState:  "/xdg/state/herdarchy",
			wantCache:  "/xdg/cache/herdarchy",
		},
		{
			name:       "home fallback",
			env:        map[string]string{"HOME": "/home/user"},
			wantConfig: "/home/user/.config/herdarchy",
			wantState:  "/home/user/.local/state/herdarchy",
			wantCache:  "/home/user/.cache/herdarchy",
		},
		{
			name:       "relative xdg variables are ignored",
			env:        map[string]string{"XDG_CONFIG_HOME": "config", "XDG_STATE_HOME": "state", "XDG_CACHE_HOME": "cache", "HOME": "/home/user"},
			wantConfig: "/home/user/.config/herdarchy",
			wantState:  "/home/user/.local/state/herdarchy",
			wantCache:  "/home/user/.cache/herdarchy",
		},
		{
			name:        "no usable variable",
			env:         map[string]string{"HOME": "relative"},
			configFails: true,
			stateFails:  true,
			cacheFails:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(k string) string { return tc.env[k] }
			got, err := ConfigDir(getenv)
			if tc.configFails != (err != nil) || got != tc.wantConfig {
				t.Errorf("ConfigDir = %q, %v; want %q", got, err, tc.wantConfig)
			}
			got, err = StateDir(getenv)
			if tc.stateFails != (err != nil) || got != tc.wantState {
				t.Errorf("StateDir = %q, %v; want %q", got, err, tc.wantState)
			}
			got, err = CacheDir(getenv)
			if tc.cacheFails != (err != nil) || got != tc.wantCache {
				t.Errorf("CacheDir = %q, %v; want %q", got, err, tc.wantCache)
			}
		})
	}
}
