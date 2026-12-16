package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeFile(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadWithoutFilesReturnsDefaults(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "missing"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(cfg, Default()) {
		t.Fatalf("cfg = %+v, want defaults %+v", cfg, Default())
	}
	if cfg.Patrol.DueToken != "due" || cfg.Patrol.ConfirmPasses != 2 || len(cfg.Patrol.WaitingTokens) != 0 {
		t.Fatalf("defaults = %+v", cfg.Patrol)
	}
}

func TestPrivateFileOverridesPublicFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, PublicFile, `
[patrol]
leads = ["lead-a"]
confirm_passes = 3
waiting_tokens = ["public-waiting"]

[notify]
title = "public title"
`)
	writeFile(t, dir, PrivateFile, `
[patrol]
leads = ["lead-b", "lead-c"]
waiting_tokens = ["example-waiting"]

[notify]
queue_command = "/usr/local/bin/example-queue"
`)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := Config{
		Patrol: Patrol{
			Leads:         []string{"lead-b", "lead-c"},
			DueToken:      "due",
			WaitingTokens: []string{"example-waiting"},
			ConfirmPasses: 3,
		},
		Notify: Notify{Title: "public title", QueueCommand: "/usr/local/bin/example-queue"},
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("cfg = %+v, want %+v", cfg, want)
	}
}

func TestLoadRejectsBadFiles(t *testing.T) {
	cases := map[string]struct{ text, want string }{
		"unknown key":     {"[patrol]\nlead = [\"lead-a\"]\n", "unknown keys: patrol.lead"},
		"bad syntax":      {"[patrol\n", PublicFile},
		"wrong type":      {"[patrol]\nconfirm_passes = \"two\"\n", "confirm_passes"},
		"zero passes":     {"[patrol]\nconfirm_passes = 0\n", "confirm_passes must be at least 1"},
		"empty lead":      {"[patrol]\nleads = [\"\"]\n", "patrol.leads"},
		"empty due token": {"[patrol]\ndue_token = \"\"\n", "patrol.due_token"},
		"empty waiting":   {"[patrol]\nwaiting_tokens = [\" \"]\n", "patrol.waiting_tokens"},
		"empty title":     {"[notify]\ntitle = \"\"\n", "notify.title"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, PublicFile, tc.text)
			_, err := Load(dir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}
