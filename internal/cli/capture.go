package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func newCaptureCmd(env Env) *cobra.Command {
	return newParent("capture", "Extract and dispose unrecorded commitments and deferred questions from transcripts",
		newCaptureSweepCmd(env),
		newCaptureListCmd(env),
		newCaptureLinkCmd(env),
		newCaptureDismissCmd(env),
	)
}

func newCaptureSweepCmd(env Env) *cobra.Command {
	var transcript, role string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "sweep --transcript PATH [--role ROLE]",
		Short: "Scan a transcript for unrecorded commitments or deferred questions into capture_candidates",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(transcript) == "" {
				return errors.New("--transcript must not be empty")
			}
			return done(runCaptureSweep(cmd.Context(), env, transcript, role, asJSON))
		},
	}
	cmd.Flags().StringVar(&transcript, "transcript", "", "path to session transcript (JSONL or plain text)")
	cmd.Flags().StringVar(&role, "role", "", "role owning the transcript (auto-detected if omitted)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func newCaptureListCmd(env Env) *cobra.Command {
	var role string
	var all, asJSON bool
	var limit int
	cmd := &cobra.Command{
		Use:   "list [--role ROLE] [--all]",
		Short: "List open (or all) capture candidates",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runCaptureList(cmd.Context(), env, role, all, limit, asJSON))
		},
	}
	cmd.Flags().StringVar(&role, "role", "", "filter candidates to one role")
	cmd.Flags().BoolVar(&all, "all", false, "include linked and dismissed candidates")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum candidates to return")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func newCaptureLinkCmd(env Env) *cobra.Command {
	var targetID string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "link CANDIDATE_ID --to TARGET_ID",
		Short: "Dispose a capture candidate by linking it to a recorded mail, task, or decision ID",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(targetID) == "" {
				return errors.New("--to must not be empty")
			}
			return done(runCaptureLink(cmd.Context(), env, args[0], targetID, asJSON))
		},
	}
	cmd.Flags().StringVar(&targetID, "to", "", "recorded mail, task, or decision ID covering this candidate")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func newCaptureDismissCmd(env Env) *cobra.Command {
	var reason string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "dismiss CANDIDATE_ID --reason TEXT",
		Short: "Dispose a capture candidate as non-actionable with an explicit reason",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(reason) == "" {
				return errors.New("--reason must not be empty")
			}
			return done(runCaptureDismiss(cmd.Context(), env, args[0], reason, asJSON))
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "why this candidate does not require tracking")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

type captureCandidateInput struct {
	SourceSpan string `json:"source_span"`
	Summary    string `json:"summary"`
}

type captureExtractorRequest struct {
	Role  string   `json:"role"`
	Turns []string `json:"turns"`
}

type captureExtractorResponse struct {
	Candidates []captureCandidateInput `json:"candidates"`
}

type transcriptReadError struct {
	err error
}

func (e *transcriptReadError) Error() string { return e.err.Error() }
func (e *transcriptReadError) Unwrap() error { return e.err }

func captureSweepFailure(err error) *failure {
	var tre *transcriptReadError
	if errors.As(err, &tre) {
		return &failure{
			code:    "invalid_invocation",
			scope:   "cli",
			exit:    ExitError,
			message: tre.Error(),
			next:    "Check that --transcript exists and is readable.",
		}
	}
	return storeFailure(err)
}

func transcriptScopeID(path string) string {
	canonical := path
	if abs, err := filepath.Abs(path); err == nil {
		canonical = abs
	}
	sum := sha256.Sum256([]byte(filepath.Clean(canonical)))
	return hex.EncodeToString(sum[:6])
}

// sweepTranscriptToStore parses transcriptPath, runs the pluggable extractor
// (when [capture].command is set) or the built-in cue detector, and upserts
// deduplicated capture_candidates into the store.
func sweepTranscriptToStore(ctx context.Context, env Env, d deployment, role, transcriptPath string) (created []store.CaptureCandidate, openCount int, err error) {
	turns, err := readTranscriptTurns(transcriptPath)
	if err != nil {
		return nil, 0, err
	}
	scopeID := transcriptScopeID(transcriptPath)
	var extracted []captureCandidateInput
	if cmd := strings.TrimSpace(d.cfg.Capture.Command); cmd != "" {
		extTimeout := 20 * time.Second
		if deadline, ok := ctx.Deadline(); ok {
			remaining := time.Until(deadline)
			half := remaining / 2
			if half < 200*time.Millisecond {
				half = 200 * time.Millisecond
			}
			if half < extTimeout {
				extTimeout = half
			}
		}
		extCtx, cancel := context.WithTimeout(ctx, extTimeout)
		extracted, err = runCaptureExtractorCommand(extCtx, cmd, role, turns)
		cancel()
		if err != nil {
			// Fall back to deterministic extraction if custom extractor fails so compaction never loses commitments.
			extracted = extractCaptureCuesDeterministic(scopeID, turns)
		}
	} else {
		extracted = extractCaptureCuesDeterministic(scopeID, turns)
	}

	err = store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		for _, item := range extracted {
			summary := strings.TrimSpace(item.Summary)
			if summary == "" {
				continue
			}
			rec, isNew, werr := tx.UpsertCaptureCandidate(store.CaptureCandidate{
				Role:       role,
				SourceSpan: strings.TrimSpace(item.SourceSpan),
				Summary:    summary,
			})
			if werr != nil {
				return werr
			}
			if isNew {
				created = append(created, rec)
			}
		}
		var cerr error
		openCount, cerr = tx.OpenCaptureCount(role)
		if cerr != nil {
			return cerr
		}
		_, _ = tx.RecordEnforcerEvent(store.EnforcerEvent{
			Enforcer: "capture_sweep",
			Role:     role,
			Decision: "ok",
			Detail:   fmt.Sprintf("new=%d open=%d", len(created), openCount),
		})
		return nil
	})
	return created, openCount, err
}

func runCaptureSweep(ctx context.Context, env Env, transcriptPath, explicitRole string, asJSON bool) int {
	r := reply{command: "capture sweep", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	role := resolveEvidenceRole(ctx, env, explicitRole)
	created, openCount, err := sweepTranscriptToStore(ctx, env, d, role, transcriptPath)
	if err != nil {
		r.failure = captureSweepFailure(err)
		return report(env, asJSON, r)
	}
	if created == nil {
		created = []store.CaptureCandidate{}
	}
	r.outcome = OutcomeOK
	r.data = map[string]any{
		"role":       role,
		"created":    created,
		"open_count": openCount,
	}
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "capture sweep (%s): %d new candidate(s), %d open total\n", role, len(created), openCount)
		return err
	}
	return report(env, asJSON, r)
}

func runCaptureList(ctx context.Context, env Env, role string, all bool, limit int, asJSON bool) int {
	r := reply{command: "capture list", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var list []store.CaptureCandidate
	err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		var rerr error
		list, rerr = s.ListCaptureCandidates(role, all, limit)
		return rerr
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	if list == nil {
		list = []store.CaptureCandidate{}
	}
	r.outcome = OutcomeOK
	r.data = map[string]any{"candidates": list}
	r.human = func(w io.Writer) error {
		if len(list) == 0 {
			_, err := fmt.Fprintln(w, "no capture candidates")
			return err
		}
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		if _, err := fmt.Fprintln(tw, "ID\tROLE\tSTATUS\tSPAN\tSUMMARY"); err != nil {
			return err
		}
		for _, c := range list {
			if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
				c.CandidateID, c.Role, c.Status, c.SourceSpan, c.Summary); err != nil {
				return err
			}
		}
		return tw.Flush()
	}
	return report(env, asJSON, r)
}

func runCaptureLink(ctx context.Context, env Env, id, targetID string, asJSON bool) int {
	r := reply{command: "capture link", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var rec store.CaptureCandidate
	err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var werr error
		rec, werr = tx.LinkCaptureCandidate(id, targetID)
		return werr
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	r.outcome, r.data = OutcomeOK, rec
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "capture %s LINKED -> %s (%s)\n", rec.CandidateID, rec.LinkedID, rec.UpdatedAt.UTC().Format(patrol.DueLayout))
		return err
	}
	return report(env, asJSON, r)
}

func runCaptureDismiss(ctx context.Context, env Env, id, reason string, asJSON bool) int {
	r := reply{command: "capture dismiss", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var rec store.CaptureCandidate
	err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var werr error
		rec, werr = tx.DismissCaptureCandidate(id, reason)
		return werr
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	r.outcome, r.data = OutcomeOK, rec
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "capture %s DISMISSED (%q)\n", rec.CandidateID, rec.DispositionReason)
		return err
	}
	return report(env, asJSON, r)
}

func readTranscriptTurns(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, &transcriptReadError{err: fmt.Errorf("open transcript %s: %w", path, err)}
	}
	defer f.Close()
	var turns []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "{") {
			if txt, isJSON := extractJSONLTurnText(line); isJSON {
				if txt != "" {
					turns = append(turns, txt)
				}
				continue
			}
		}
		turns = append(turns, line)
	}
	if err := sc.Err(); err != nil {
		return nil, &transcriptReadError{err: fmt.Errorf("read transcript %s: %w", path, err)}
	}
	return turns, nil
}

func extractJSONLTurnText(line string) (string, bool) {
	var obj map[string]any
	if err := json.Unmarshal([]byte(line), &obj); err != nil {
		return "", false
	}
	for _, key := range []string{"text", "content", "message", "body"} {
		if s := extractContentValue(obj[key]); s != "" {
			return s, true
		}
	}
	for _, container := range []string{"message", "payload"} {
		if nested, ok := obj[container].(map[string]any); ok {
			if s := extractContentValue(nested["content"]); s != "" {
				return s, true
			}
			if s := extractContentValue(nested["text"]); s != "" {
				return s, true
			}
		}
	}
	return "", true
}

func extractContentValue(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case []any:
		var parts []string
		for _, item := range x {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if s, ok := m["text"].(string); ok && strings.TrimSpace(s) != "" {
				parts = append(parts, strings.TrimSpace(s))
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func runCaptureExtractorCommand(ctx context.Context, cmdStr, role string, turns []string) ([]captureCandidateInput, error) {
	payload, err := json.Marshal(captureExtractorRequest{Role: role, Turns: turns})
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "sh", "-c", cmdStr)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("capture extractor command failed: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	var resp captureExtractorResponse
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		return nil, fmt.Errorf("decode capture extractor output: %w", err)
	}
	return resp.Candidates, nil
}

var reCaptureCue = regexp.MustCompile(`(?i)\b(TODO|FOLLOWUP|FOLLOW-UP|DEFERRED|OPEN QUESTION|UNANSWERED|WILL FOLLOW UP|NEED TO CHECK|LATER)\b|後で|あとで|次回|別途|保留|未回答|確認が必要`)

func extractCaptureCuesDeterministic(scopeID string, turns []string) []captureCandidateInput {
	var out []captureCandidateInput
	for i, turn := range turns {
		for j, sub := range strings.Split(turn, "\n") {
			s := strings.TrimSpace(sub)
			if s == "" || !reCaptureCue.MatchString(s) {
				continue
			}
			if r := []rune(s); len(r) > 200 {
				s = string(r[:200]) + "…"
			}
			span := fmt.Sprintf("turn:%d:%d", i+1, j+1)
			if scopeID != "" {
				span = scopeID + ":" + span
			}
			out = append(out, captureCandidateInput{
				SourceSpan: span,
				Summary:    s,
			})
		}
	}
	return out
}
