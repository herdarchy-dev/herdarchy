package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
)

// More exit codes; see ExitOK, ExitError and ExitTempFail.
const (
	// ExitRefused: a deterministic gate refused the request.
	ExitRefused = 2
	// ExitInteractive: stopped at a dialog that needs a person.
	ExitInteractive = 3
)

// exitRank orders exit codes for a mixed result: 1 > 3 > 2 > 75 > 0.
var exitRank = map[int]int{ExitOK: 0, ExitTempFail: 1, ExitRefused: 2, ExitInteractive: 3, ExitError: 4}

// Worst returns the exit code that wins for a result made of items with the
// given codes. A code outside the defined set counts as ExitError.
func Worst(codes ...int) int {
	worst := ExitOK
	for _, c := range codes {
		if _, ok := exitRank[c]; !ok {
			c = ExitError
		}
		if exitRank[c] > exitRank[worst] {
			worst = c
		}
	}
	return worst
}

// SchemaVersion is the major version of the JSON result document.
const SchemaVersion = 1

// Outcome summarizes a command's result.
type Outcome string

// Outcomes.
const (
	OutcomeOK      Outcome = "ok"
	OutcomeEmpty   Outcome = "empty"
	OutcomePreview Outcome = "preview"
	OutcomePartial Outcome = "partial"
	OutcomeError   Outcome = "error"
)

// Result is the JSON document a command writes with --json.
type Result struct {
	SchemaVersion int     `json:"schema_version"`
	Command       *string `json:"command"`
	Outcome       Outcome `json:"outcome"`
	// Data is a JSON object; an empty object when nothing is available.
	Data        any        `json:"data"`
	OperationID *string    `json:"operation_id"`
	Error       *ErrorInfo `json:"error"`
}

// ErrorInfo describes why a command failed, without secrets or raw backend
// output.
type ErrorInfo struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	Scope      string `json:"scope"`
	NextAction string `json:"next_action"`
}

// resultAnnotation marks a command whose --json output is a Result.
const resultAnnotation = "herdarchy.result"

// writesResult marks cmd as writing a Result with --json, so that a parse
// error after --json is reported as one.
func writesResult(cmd *cobra.Command) *cobra.Command {
	if cmd.Annotations == nil {
		cmd.Annotations = map[string]string{}
	}
	cmd.Annotations[resultAnnotation] = "true"
	return cmd
}

// commandName returns the canonical name of cmd, such as "lead list", or nil
// for the root command.
func commandName(cmd *cobra.Command) *string {
	if cmd == nil || !cmd.HasParent() {
		return nil
	}
	name := strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name()+" ")
	return &name
}

// failure is a refusal or fault with a stable code.
type failure struct {
	code    string
	scope   string
	message string
	next    string
	exit    int
}

func (f *failure) info() *ErrorInfo {
	if f == nil {
		return nil
	}
	return &ErrorInfo{Code: f.code, Message: f.message, Scope: f.scope, NextAction: f.next}
}

// reply is what a command that writes a Result reports.
type reply struct {
	command string
	outcome Outcome
	// data is the JSON data; unused for OutcomeError.
	data any
	// failure is set for OutcomeError and OutcomePartial.
	failure *failure
	// human writes the result as text; unused for OutcomeError.
	human func(w io.Writer) error
}

// report writes r: a Result with asJSON, otherwise text on stdout. A failure
// is also written on stderr. It returns the exit code.
func report(env Env, asJSON bool, r reply) int {
	code := ExitOK
	if f := r.failure; f != nil {
		code = f.exit
		fmt.Fprintf(env.Stderr, "herdarchy %s: %s\n%s\n", r.command, f.message, f.next)
	}
	if r.outcome == OutcomeError {
		r.data, r.human = nil, nil
	}
	if asJSON {
		return writeResult(env, Result{Command: &r.command, Outcome: r.outcome, Data: r.data, Error: r.failure.info()}, code)
	}
	if r.human != nil {
		if err := r.human(env.Stdout); err != nil {
			// Run reports the write error.
			return ExitError
		}
	}
	return code
}

// writeResult writes r as one JSON object and a newline. A failed write
// returns ExitError; Run reports the write error.
func writeResult(env Env, r Result, code int) int {
	r.SchemaVersion = SchemaVersion
	if r.Data == nil {
		r.Data = struct{}{}
	}
	data, err := json.Marshal(r)
	if err != nil {
		fmt.Fprintf(env.Stderr, "herdarchy: encode result: %v\n", err)
		return ExitError
	}
	if _, err := env.Stdout.Write(append(data, '\n')); err != nil {
		return ExitError
	}
	return code
}
