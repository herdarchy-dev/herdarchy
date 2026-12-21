package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestEvidenceListHeadPrefix(t *testing.T) {
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	getenv := func(key string) string {
		switch key {
		case "HOME":
			return filepath.Dir(h.configHome)
		case "XDG_CONFIG_HOME":
			return h.configHome
		case "XDG_STATE_HOME":
			return h.stateHome
		}
		return ""
	}
	run := func(args ...string) (int, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := Run(context.Background(), args, Env{
			Stdin:  strings.NewReader(""),
			Stdout: &stdout,
			Stderr: &stderr,
			Getenv: getenv,
			Runner: command.Exec{Timeout: 30 * time.Second},
			Now:    func() time.Time { return clock },
		})
		return code, stdout.String() + stderr.String()
	}
	const full = "82210d44f633a1b2c3d4e5f60718293a4b5c6d7e"
	const other = "82210d9999999999999999999999999999999999"
	for _, head := range []string{full, other} {
		if code, out := run("evidence", "run", "--role", "r", "--head", head, "--", "true"); code != ExitOK {
			t.Fatalf("evidence run: exit=%d output=%s", code, out)
		}
	}
	count := func(args ...string) int {
		t.Helper()
		code, out := run(append([]string{"evidence", "list", "--json"}, args...)...)
		if code != ExitOK {
			t.Fatalf("evidence list %v: exit=%d output=%s", args, code, out)
		}
		var res struct {
			Data struct {
				Evidence []store.EvidenceRecord `json:"evidence"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("decode: %v (%s)", err, out)
		}
		return len(res.Data.Evidence)
	}
	if n := count("--head", full); n != 1 {
		t.Errorf("full SHA lists %d rows, want 1", n)
	}
	if n := count("--head", full[:12]); n != 1 {
		t.Errorf("12-character prefix lists %d rows, want 1", n)
	}
	if n := count("--head", strings.ToUpper(full[:7])); n != 1 {
		t.Errorf("upper-case 7-character prefix lists %d rows, want 1", n)
	}
	for name, head := range map[string]string{"too short": full[:6], "not hex": "82210dzz"} {
		code, out := run("evidence", "list", "--head", head)
		if code != ExitRefused || !strings.Contains(out, "--head") {
			t.Errorf("%s: exit=%d output=%s; want exit %d and a message naming --head", name, code, out, ExitRefused)
		}
	}
}
