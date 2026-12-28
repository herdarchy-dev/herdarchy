package remote

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type argvRunner struct {
	args []string
	out  []byte
}

func (r *argvRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if name != "ssh" && name != "herdr" {
		return nil, nil
	}
	r.args = args
	return r.out, nil
}

func TestRunSSHUsesConfiguredConnectTimeoutAndHardening(t *testing.T) {
	for _, tc := range []struct{ name, config, timeout string }{
		{"default", "", "ConnectTimeout=15"},
		{"configured", "[remote]\nconnect_timeout_seconds = 40\n", "ConnectTimeout=40"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfgHome := t.TempDir()
			dir := filepath.Join(cfgHome, "herdarchy")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "herdarchy.toml"), []byte(tc.config), 0o600); err != nil {
				t.Fatal(err)
			}
			runner := &argvRunner{}
			getenv := func(k string) string {
				if k == "XDG_CONFIG_HOME" {
					return cfgHome
				}
				return ""
			}
			if _, err := RunSSH(context.Background(), runner, getenv, "host", "true", time.Second); err != nil {
				t.Fatal(err)
			}
			want := []string{"-o", "BatchMode=yes", "-o", tc.timeout, "-o", "ControlMaster=no", "-o", "ControlPath=none", "-o", "ControlPersist=no", "-o", "ClearAllForwardings=yes", "--", "host", "true"}
			if !slices.Equal(runner.args, want) {
				t.Fatalf("ssh args = %v, want %v", runner.args, want)
			}
		})
	}
}

func TestRunSSHRejectsInvalidConfigAndTarget(t *testing.T) {
	cfgHome := t.TempDir()
	dir := filepath.Join(cfgHome, "herdarchy")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "herdarchy.toml"), []byte("[remote]\nconnect_timeout_seconds = 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &argvRunner{}
	getenv := func(k string) string {
		if k == "XDG_CONFIG_HOME" {
			return cfgHome
		}
		return ""
	}
	_, err := RunSSH(context.Background(), runner, getenv, "host", "true", time.Second)
	if !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), "connect_timeout_seconds") || runner.args != nil {
		t.Fatalf("err = %v, ssh args = %v; want config error and no ssh call", err, runner.args)
	}
	_, err = RunSSH(context.Background(), runner, getenv, "-host", "true", time.Second)
	if err == nil || !strings.Contains(err.Error(), "unsafe ssh target") {
		t.Fatalf("invalid target error = %v", err)
	}
}

func TestListMachinesStrictFiltersUnsafeAndDuplicateEntries(t *testing.T) {
	runner := &argvRunner{out: []byte(`[
		{"label":" box ","target":"","enabled":true},
		{"label":"bad label","target":"host","enabled":true},
		{"label":"unsafe-target","target":"host with space","enabled":true},
		{"label":"disabled","target":"disabled","enabled":false},
		{"label":"box","target":"other","enabled":true},
		{"label":"node-2","target":"node-2.example","enabled":true}
	]`)}
	var stderr bytes.Buffer
	machines, err := ListMachinesStrict(context.Background(), runner, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	want := []Machine{{Label: "box", Target: "box", Enabled: true}, {Label: "node-2", Target: "node-2.example", Enabled: true}}
	if !slices.Equal(machines, want) {
		t.Fatalf("machines = %+v, want %+v", machines, want)
	}
	if !strings.Contains(stderr.String(), `skipping unsafe machine label "bad label"`) || !strings.Contains(stderr.String(), `skipping "unsafe-target" with unsafe ssh target "host with space"`) {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestForEachBoundedRespectsLimitAndIndexes(t *testing.T) {
	if SweepConcurrency != 2 {
		t.Fatalf("SweepConcurrency = %d, want 2", SweepConcurrency)
	}
	items := []int{0, 1, 2, 3, 4}
	started := make(chan struct{}, len(items))
	release := make(chan struct{})
	var current, maximum atomic.Int32
	var mu sync.Mutex
	seen := make([]bool, len(items))
	done := make(chan struct{})
	go func() {
		ForEachBounded(items, SweepConcurrency, func(index, item int) {
			active := current.Add(1)
			for old := maximum.Load(); active > old && !maximum.CompareAndSwap(old, active); old = maximum.Load() {
			}
			started <- struct{}{}
			<-release
			mu.Lock()
			seen[index] = item == index
			mu.Unlock()
			current.Add(-1)
		})
		close(done)
	}()
	<-started
	<-started
	select {
	case <-started:
		t.Fatal("started more than the configured limit")
	default:
	}
	close(release)
	<-done
	if got := maximum.Load(); got != 2 {
		t.Fatalf("maximum concurrency = %d, want 2", got)
	}
	for i, ok := range seen {
		if !ok {
			t.Errorf("index %d was not processed with its original item", i)
		}
	}
}
