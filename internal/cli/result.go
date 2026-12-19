package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
)

// ExitRefused is the exit code for a request a deterministic gate refused;
// see ExitOK, ExitError and ExitTempFail for the others.
const ExitRefused = 2

// SchemaVersion is the major version of the JSON result document.
const SchemaVersion = 1

// Outcome summarizes a command's result.
type Outcome string

// Outcomes.
const (
	OutcomeOK      Outcome = "ok"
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

// commandName returns the canonical name of cmd, such as "store init", or nil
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

// Error returns the message, so that a failure can be returned as an error.
func (f *failure) Error() string { return f.message }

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
	// data is the JSON data; cleared for OutcomeError unless keepData is true.
	data     any
	keepData bool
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
		if !r.keepData {
			r.data = nil
		}
		r.human = nil
	}
	if asJSON {
		res := Result{
			Command: &r.command,
			Outcome: r.outcome,
			Data:    r.data,
			Error:   r.failure.info(),
		}
		return writeResult(env, res, code)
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
