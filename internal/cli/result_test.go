package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/command/commandtest"
)

func TestWorst(t *testing.T) {
	cases := []struct {
		codes []int
		want  int
	}{
		{nil, ExitOK},
		{[]int{ExitOK, ExitOK}, ExitOK},
		{[]int{ExitOK, ExitTempFail}, ExitTempFail},
		{[]int{ExitTempFail, ExitRefused}, ExitRefused},
		{[]int{ExitRefused, ExitInteractive}, ExitInteractive},
		{[]int{ExitInteractive, ExitError}, ExitError},
		{[]int{ExitError, ExitTempFail, ExitInteractive, ExitRefused, ExitOK}, ExitError},
		{[]int{ExitTempFail, ExitInteractive, ExitTempFail}, ExitInteractive},
		{[]int{ExitOK, 9}, ExitError},
	}
	for _, tc := range cases {
		if got := Worst(tc.codes...); got != tc.want {
			t.Errorf("Worst(%v) = %d, want %d", tc.codes, got, tc.want)
		}
	}
}

// probeCmd is a test command that writes a Result with --json.
func probeCmd(env Env) *cobra.Command {
	var asJSON bool
	var count int
	cmd := &cobra.Command{
		Use:  "probe",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			name := "probe"
			return done(writeResult(env, Result{Command: &name, Outcome: OutcomeOK}, ExitOK))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "")
	cmd.Flags().IntVar(&count, "count", 0, "")
	return writesResult(cmd)
}

// runProbe runs the CLI with probe added to the commands.
func runProbe(t *testing.T, stdout io.Writer, args ...string) (int, string) {
	t.Helper()
	var stderr bytes.Buffer
	out := &trackingWriter{w: stdout}
	env := Env{
		Stdout: out,
		Stderr: &stderr,
		Getenv: func(string) string { return "" },
		Runner: &commandtest.Fake{},
		Now:    func() time.Time { return clock },
	}
	root := newRoot(env)
	root.AddCommand(probeCmd(env))
	return execute(context.Background(), root, args, env, out), stderr.String()
}

func TestResultDocument(t *testing.T) {
	var stdout bytes.Buffer
	code, stderr := runProbe(t, &stdout, "probe", "--json")
	if code != ExitOK || stderr != "" {
		t.Fatalf("exit = %d, stderr %q", code, stderr)
	}
	want := `{"schema_version":1,"command":"probe","outcome":"ok","data":{},"operation_id":null,"error":null}` + "\n"
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
}

func TestParseErrorAfterJSONIsAJSONError(t *testing.T) {
	var stdout bytes.Buffer
	code, stderr := runProbe(t, &stdout, "probe", "--json", "--count=many")
	if code != ExitError {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr, "--count") || !strings.Contains(stderr, "Run 'herdarchy probe --help' for usage.") {
		t.Fatalf("stderr = %q, want the parse error and the help pointer", stderr)
	}
	if strings.Count(stdout.String(), "\n") != 1 {
		t.Fatalf("stdout = %q, want one JSON object and a newline", stdout.String())
	}
	var got Result
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("stdout is not a result: %v\n%s", err, stdout.String())
	}
	if got.SchemaVersion != 1 || got.Command == nil || *got.Command != "probe" || got.Outcome != OutcomeError ||
		got.OperationID != nil || got.Error == nil || got.Error.Code != "invalid_invocation" ||
		got.Error.Scope != "invocation" || !strings.Contains(got.Error.NextAction, "herdarchy probe --help") {
		t.Fatalf("result = %+v (error %+v)", got, got.Error)
	}
	if data, ok := got.Data.(map[string]any); !ok || len(data) != 0 {
		t.Fatalf("data = %#v, want an empty object", got.Data)
	}
}

func TestParseErrorWithoutJSONModeIsText(t *testing.T) {
	cases := [][]string{
		{"probe", "--count=many", "--json"}, // --json comes after the error
		{"probe", "--json=false", "--count=many"},
		{"probe", "--count=many"},
		{"patrol", "--json", "--bogus"}, // patrol does not write a Result
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var stdout bytes.Buffer
			code, stderr := runProbe(t, &stdout, args...)
			if code != ExitError || stdout.Len() != 0 || !strings.Contains(stderr, "for usage.") {
				t.Fatalf("exit %d, stdout %q, stderr %q; want 1 and the error on stderr only", code, stdout.String(), stderr)
			}
		})
	}
}

func TestResultEncodeFailureFails(t *testing.T) {
	var stdout, stderr bytes.Buffer
	env := Env{Stdout: &stdout, Stderr: &stderr}
	name := "probe"
	code := writeResult(env, Result{Command: &name, Outcome: OutcomeOK, Data: map[string]any{"bad": make(chan int)}}, ExitOK)
	if code != ExitError || stdout.Len() != 0 || !strings.HasPrefix(stderr.String(), "herdarchy: encode result: ") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 1, nothing on stdout and the encode error", code, stdout.String(), stderr.String())
	}
}

func TestResultWriteFailureFails(t *testing.T) {
	for _, args := range [][]string{{"probe", "--json"}, {"probe", "--json", "--count=many"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, stderr := runProbe(t, failingWriter{}, args...)
			if code != ExitError || !strings.Contains(stderr, "output closed") {
				t.Fatalf("exit %d, stderr %q; want 1 and the write error", code, stderr)
			}
		})
	}
}
