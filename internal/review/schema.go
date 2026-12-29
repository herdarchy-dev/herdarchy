package review

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// Response is the strict structured verdict returned by an independent reviewer.
type Response struct {
	Verdict             string                `json:"verdict"`
	DeletionOpportunity string                `json:"deletion_opportunity"`
	Findings            []store.ReviewFinding `json:"findings"`
}

// ResponseJSONSchema is the JSON Schema passed to agy (--json-schema),
// claude (--json-schema), and codex (--output-schema) to enforce strict
// structured review output.
const ResponseJSONSchema = `{"type":"object","additionalProperties":false,"required":["verdict","deletion_opportunity","findings"],"properties":{"verdict":{"type":"string","enum":["ACCEPT","REJECT"]},"deletion_opportunity":{"type":"string","minLength":1},"findings":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["severity","location","impact","evidence"],"properties":{"severity":{"type":"string","enum":["blocker","advisory"]},"location":{"type":"string","minLength":1},"impact":{"type":"string","minLength":1},"evidence":{"type":"string","minLength":1}}}}}}`

var reTruncatedMarker = regexp.MustCompile(`(?i)<\s*truncated\b`)

// reReviewerText marks reviewer output, including malformed or escaped verdicts and successful agy envelopes.
var reReviewerText = regexp.MustCompile(`(?i:verdict\W{0,8}(?:accept|reject)\b|deletion_opportunity|"status"\s*:\s*"success")|\b(?:ACCEPT|REJECT)\b`)
var reTerminalUsageLimit = regexp.MustCompile(`(?i)^\s*(?:(?:api )?error:?\s*429\b|(?:(?:api )?error:?\s*)?(?:http 429\b|resource_exhausted\b|status(?: code)? 429\b|429 too many requests\b|too many requests\b|rate limit (?:reached|exceeded)\b|rate_limit(?:_error|_exceeded)?\b|quota exceeded\b|insufficient_quota\b|spend_limit_exceeded\b|budget exceeded\b|credits exhausted\b|usage limit exceeded\b|stream disconnected[^\n]*rate limit))`)
var reUsageLimitCode = regexp.MustCompile(`(?i)(\b429\b|resource[_-]?exhausted|budget[_-]?exceeded|rate[_-]?limit|too[_-]?many[_-]?requests|usage[_-]?limit|quota|spend[_-]?limit|credit[_-]?balance)`)

// ContainsTruncationMarker reports whether transport/tool output contains a
// truncation sentinel such as `<truncated ...>`.
func ContainsTruncationMarker(texts ...string) bool {
	for _, s := range texts {
		if reTruncatedMarker.MatchString(s) {
			return true
		}
	}
	return false
}

// ParseAndValidateResponse parses raw JSON into Response and enforces all
// structural and semantic invariants fail-closed, rejecting trailing tokens.
func ParseAndValidateResponse(raw string) (Response, error) {
	if ContainsTruncationMarker(raw) {
		return Response{}, errors.New("reviewer output contains a <truncated> marker")
	}
	var resp Response
	dec := json.NewDecoder(strings.NewReader(strings.TrimSpace(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&resp); err != nil {
		return Response{}, fmt.Errorf("invalid reviewer JSON: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return Response{}, errors.New("invalid reviewer JSON: unexpected trailing tokens")
	}
	if err := ValidateResponse(resp); err != nil {
		return Response{}, err
	}
	return resp, nil
}

// ValidateResponse enforces verdict/finding consistency and required fields.
func ValidateResponse(resp Response) error {
	resp.Verdict = strings.ToUpper(strings.TrimSpace(resp.Verdict))
	if resp.Verdict != store.VerdictAccept && resp.Verdict != store.VerdictReject {
		return fmt.Errorf("invalid verdict %q (want ACCEPT or REJECT)", resp.Verdict)
	}
	if strings.TrimSpace(resp.DeletionOpportunity) == "" {
		return errors.New("deletion_opportunity must not be empty")
	}
	if resp.Findings == nil {
		return errors.New("findings must be a JSON array (use [] when empty)")
	}
	blockers := 0
	for i, f := range resp.Findings {
		switch f.Severity {
		case "blocker":
			blockers++
		case "advisory":
		default:
			return fmt.Errorf("findings[%d]: invalid severity %q (want blocker or advisory)", i, f.Severity)
		}
		if strings.TrimSpace(f.Location) == "" || strings.TrimSpace(f.Impact) == "" || strings.TrimSpace(f.Evidence) == "" {
			return fmt.Errorf("findings[%d]: location, impact, and evidence are required", i)
		}
		if ContainsTruncationMarker(f.Location, f.Impact, f.Evidence) {
			return fmt.Errorf("findings[%d]: contains truncation marker", i)
		}
	}
	if ContainsTruncationMarker(resp.DeletionOpportunity) {
		return errors.New("deletion_opportunity contains truncation marker")
	}
	if resp.Verdict == store.VerdictAccept && blockers > 0 {
		return fmt.Errorf("contradictory output: verdict is ACCEPT with %d blocker finding(s)", blockers)
	}
	if resp.Verdict == store.VerdictReject && blockers == 0 {
		return errors.New("contradictory output: verdict is REJECT with 0 blocker findings")
	}
	return nil
}

type agyEnvelope struct {
	Status           string          `json:"status"`
	Error            string          `json:"error"`
	Response         string          `json:"response"`
	StructuredOutput json.RawMessage `json:"structured_output"`
}

type agyStreamEvent struct {
	Event  string       `json:"event"`
	Result *agyEnvelope `json:"result"`
}

// agyFailure is the CLI's own error text from a failed agy envelope.
type agyFailure string

func (e agyFailure) Error() string { return string(e) }

// ParseAgyEnvelope extracts and validates the reviewer Response from either
// `agy --output-format stream-json` NDJSON lines (extracting the final
// `{"event":"result","result":{...}}` line) or a single-object `agy --output-format json` envelope.
func ParseAgyEnvelope(stdout string) (Response, error) {
	if ContainsTruncationMarker(stdout) {
		return Response{}, errors.New("agy output contains a <truncated> marker")
	}
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		return Response{}, errors.New("agy returned empty output")
	}

	var env *agyEnvelope
	// Scan lines in reverse for a stream-json `{"event":"result","result":{...}}` envelope.
	lines := strings.Split(trimmed, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var ev agyStreamEvent
		if err := json.Unmarshal([]byte(line), &ev); err == nil && ev.Event == "result" && ev.Result != nil {
			env = ev.Result
			break
		}
	}
	if env == nil {
		var single agyEnvelope
		if err := json.Unmarshal([]byte(trimmed), &single); err != nil {
			return Response{}, fmt.Errorf("invalid agy JSON envelope: %w", err)
		}
		env = &single
	}

	if !strings.EqualFold(strings.TrimSpace(env.Status), "SUCCESS") {
		if msg := strings.TrimSpace(env.Error); msg != "" {
			return Response{}, fmt.Errorf("agy review did not succeed: %w", agyFailure(msg))
		}
		return Response{}, fmt.Errorf("agy review did not succeed: status=%q", env.Status)
	}
	if len(env.StructuredOutput) > 0 && string(env.StructuredOutput) != "null" {
		return ParseAndValidateResponse(string(env.StructuredOutput))
	}
	extracted, ok := extractJSONObject(env.Response)
	if !ok {
		return Response{}, errors.New("agy response contained no valid structured verdict JSON")
	}
	return ParseAndValidateResponse(extracted)
}

type claudeEnvelope struct {
	Type             string          `json:"type"`
	Subtype          string          `json:"subtype"`
	IsError          bool            `json:"is_error"`
	APIErrorStatus   int             `json:"api_error_status"`
	Result           string          `json:"result"`
	StructuredOutput json.RawMessage `json:"structured_output"`
}

// ParseClaudeEnvelope extracts and validates the reviewer Response from a
// `claude -p --output-format json` envelope.
func ParseClaudeEnvelope(raw string) (Response, error) {
	if ContainsTruncationMarker(raw) {
		return Response{}, errors.New("claude output contains a <truncated> marker")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return Response{}, errors.New("claude returned empty output")
	}
	var env claudeEnvelope
	if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
		return Response{}, fmt.Errorf("invalid claude JSON envelope: %w", err)
	}
	if env.IsError || (env.Subtype != "" && env.Subtype != "success") {
		msg := strings.TrimSpace(env.Result)
		if msg == "" {
			msg = fmt.Sprintf("subtype=%q", env.Subtype)
		}
		return Response{}, fmt.Errorf("claude review did not succeed: %s", msg)
	}
	if len(env.StructuredOutput) > 0 && string(env.StructuredOutput) != "null" {
		return ParseAndValidateResponse(string(env.StructuredOutput))
	}
	extracted, ok := extractJSONObject(env.Result)
	if !ok {
		return Response{}, errors.New("claude response contained no valid structured verdict JSON")
	}
	return ParseAndValidateResponse(extracted)
}

// extractJSONObject finds JSON objects in text containing a "verdict" key
// regardless of key ordering. Multiple distinct objects fail closed.
func extractJSONObject(text string) (string, bool) {
	var first string
	for i := 0; i < len(text); i++ {
		if text[i] != '{' {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(text[i:]))
		var obj map[string]any
		if err := dec.Decode(&obj); err != nil {
			continue
		}
		if _, hasVerdict := obj["verdict"]; !hasVerdict {
			continue
		}
		canonical, err := json.Marshal(obj)
		if err != nil {
			return "", false
		}
		if first == "" {
			first = string(canonical)
		} else if first != string(canonical) {
			return "", false
		}
	}
	return first, first != ""
}

// ClassifyTransientError identifies infrastructure, Gateway, rate-limit, quota,
// budget-guard, or timeout failures. Only usage limits may trigger automatic
// fallback across review.profile_order; other transient failures remain terminal.
func ClassifyTransientError(stderr, stdout string) (transient bool, reason string, usageLimit bool) {
	type pattern struct{ needle, reason string }
	limits := []pattern{
		{"http 429", "HTTP 429 rate limit"},
		{"status 429", "HTTP 429 rate limit"},
		{"status code 429", "HTTP 429 rate limit"},
		{"rate limit", "rate limit exceeded"},
		{"rate_limit", "rate limit exceeded"},
		{"too many requests", "too many requests"},
		{"quota exceeded", "quota exhausted"},
		{"insufficient_quota", "quota exhausted"},
		{"budget guard", "budget guard refused request"},
		{"budget exceeded", "budget exhausted"},
		{"credits exhausted", "credits exhausted"},
	}
	others := []pattern{
		{"connection refused", "gateway/relay connection refused"},
		{"connection reset", "gateway/relay connection reset"},
		{"no such host", "network/DNS unreachable"},
		{"i/o timeout", "network timeout"},
		{"context deadline exceeded", "reviewer timed out"},
		{"timed out", "reviewer timed out"},
		{"502 bad gateway", "HTTP 502 bad gateway"},
		{"503 service unavailable", "HTTP 503 service unavailable"},
		{"504 gateway timeout", "HTTP 504 gateway timeout"},
		{"relay check failed", "gateway relay unavailable"},
		{"sign-in expired", "authentication expired"},
		{"please run /login", "authentication expired"},
		{"http 401", "gateway authentication failed"},
		{"401 unauthorized", "gateway authentication failed"},
	}
	cliError, reviewed := splitCLIError(stderr, stdout)
	// The most recent CLI error decides; a reviewer that answered did not hit a limit.
	lines := strings.Split(cliError, "\n")
	for i := len(lines) - 1; i >= 0 && !reviewed; i-- {
		if isUsageLimitLine(lines[i]) {
			return true, "usage limit reached", true
		}
		for _, p := range others {
			if strings.Contains(strings.ToLower(lines[i]), p.needle) {
				return true, p.reason, false
			}
		}
	}
	for _, p := range append(limits, others...) {
		if strings.Contains(strings.ToLower(cliError), p.needle) {
			return true, p.reason, false
		}
	}
	return false, "", false
}

// splitCLIError is the only place that separates CLI error text from reviewer
// text. It drops reviewer text and reports whether the reviewer answered.
func splitCLIError(stderr, stdout string) (cliError string, reviewed bool) {
	var failed agyFailure
	var claude claudeEnvelope
	if _, err := ParseAgyEnvelope(stdout); errors.As(err, &failed) {
		stdout = string(failed)
	} else if json.Unmarshal([]byte(stdout), &claude) == nil && claude.Type == "result" {
		stdout = claude.Result
		isError := claude.IsError || claude.APIErrorStatus == 429 || (claude.Subtype != "" && claude.Subtype != "success")
		reviewed = !isError || reReviewerText.MatchString(stdout)
		if claude.APIErrorStatus == 429 {
			stdout += "\nHTTP 429"
		}
	} else {
		reviewed = reReviewerText.MatchString(stdout)
	}
	if reviewed {
		stdout = ""
	}
	return patrol.StripANSI(compactJSON(stderr) + "\n" + compactJSON(stdout)), reviewed
}

// compactJSON puts a pretty-printed JSON error on one line and keeps other text.
func compactJSON(text string) string {
	var compact bytes.Buffer
	if json.Compact(&compact, []byte(text)) != nil {
		return text
	}
	return compact.String()
}

func isUsageLimitLine(line string) bool {
	var document struct {
		Type         string
		Code, Status any
		Error        struct {
			Type           string
			Code, Status   any
			ErrorCode      string `json:"error_code"`
			CodexErrorInfo any    `json:"codexErrorInfo"`
			Details        any
		} `json:"error"`
	}
	if json.Unmarshal([]byte(line), &document) == nil {
		err := document.Error
		details, _ := err.Details.(map[string]any)
		return reUsageLimitCode.MatchString(fmt.Sprintln(document.Type, document.Code, document.Status, err.Type, err.Code, err.Status, err.ErrorCode, err.CodexErrorInfo, details["error_code"]))
	}
	code, _, _ := patrol.DetectQuotaOrAPIStop(line)
	return code == patrol.InfraAPIQuotaLimit || code == patrol.InfraAPIRateLimit || reTerminalUsageLimit.MatchString(line)
}
