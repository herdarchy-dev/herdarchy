package main

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestCommandTimeoutRemainsBoundedForHerdrCalls(t *testing.T) {
	if commandTimeout != 40*time.Second {
		t.Fatalf("shared command timeout = %s, want 40s", commandTimeout)
	}
}

// The fixture harness seeds rows that no command writes; the binary must not
// link it.
func TestBinaryHasNoFixtureHarness(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for _, pkg := range strings.Fields(string(out)) {
		if strings.HasSuffix(pkg, "/internal/store/storetest") {
			t.Fatalf("the binary imports %s", pkg)
		}
	}
	if !strings.Contains(string(out), "/internal/store\n") {
		t.Fatalf("go list -deps does not list the store package:\n%s", out)
	}
}
