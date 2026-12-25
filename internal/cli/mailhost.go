package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const (
	hostClaude = "claude"
	hostCodex  = "codex"
	hostAgy    = "agy"
)

func validHost(host string) error {
	switch host {
	case hostClaude, hostCodex, hostAgy:
		return nil
	default:
		return fmt.Errorf("unknown --host %q (want claude, codex, or agy)", host)
	}
}

// normalizeHookInput adapts Codex and Antigravity JSON fields into the
// canonical hookInput fields used by the hook handlers.
func normalizeHookInput(host string, in hookInput) hookInput {
	switch host {
	case hostCodex:
		if in.PromptID == "" && in.TurnID != "" {
			in.PromptID = in.TurnID
		}
	case hostAgy:
		if in.SessionID == "" && in.ConversationID != "" {
			in.SessionID = in.ConversationID
		}
		if in.Prompt == "" && in.LastUserInput != "" {
			in.Prompt = in.LastUserInput
		}
		if in.HookEventName == "" && in.AgyHookEventName != "" {
			in.HookEventName = in.AgyHookEventName
		}
	}
	return in
}

type agyInjectOutput struct {
	InjectSteps []agyInjectStep `json:"injectSteps,omitempty"`
}

type agyInjectStep struct {
	SystemMessage *agySystemMessage `json:"systemMessage,omitempty"`
}

type agySystemMessage struct {
	SystemMessage string `json:"systemMessage"`
}

// writeContext writes delivered context text in the format required by h.host.
// Antigravity expects strict protojson on stdout even when injecting nothing.
func (h hook) writeContext(w io.Writer, text string) error {
	if h.host != hostAgy {
		if text == "" {
			return nil
		}
		_, err := io.WriteString(w, text)
		return err
	}
	if text == "" {
		_, err := io.WriteString(w, "{}\n")
		return err
	}
	out := agyInjectOutput{
		InjectSteps: []agyInjectStep{
			{SystemMessage: &agySystemMessage{SystemMessage: text}},
		},
	}
	data, err := json.Marshal(out)
	if err != nil {
		return err
	}
	_, err = w.Write(append(data, '\n'))
	return err
}

// writeStopDecision writes a Stop hook decision in the format required by h.host.
// When reason is non-empty, Claude/Codex use decision "block" and Antigravity
// uses decision "continue". When allowing stop, Antigravity emits {"decision":"allow"}.
func (h hook) writeStopDecision(w io.Writer, reason string) error {
	if reason == "" {
		if h.host == hostAgy {
			_, err := io.WriteString(w, "{\"decision\":\"allow\"}\n")
			return err
		}
		return nil
	}
	decision := "block"
	if h.host == hostAgy {
		decision = "continue"
	}
	data, err := json.Marshal(stopDecision{Decision: decision, Reason: reason})
	if err != nil {
		return err
	}
	_, err = w.Write(append(data, '\n'))
	return err
}

// writeAgyNoop writes a valid strict-protojson no-op response for Antigravity
// when a hook exits 0 without taking action.
func writeAgyNoop(w io.Writer, step string) {
	if step == "stop" {
		_, _ = io.WriteString(w, "{\"decision\":\"allow\"}\n")
		return
	}
	_, _ = io.WriteString(w, "{}\n")
}

// agyStopPromptID resolves the turn's prompt ID for an Antigravity Stop event,
// which carries continuationActive rather than an explicit prompt_id.
func agyStopPromptID(rt store.RoleTurn, in hookInput, now time.Time) string {
	if in.PromptID != "" {
		return in.PromptID
	}
	if rt.RetryCount > 0 && rt.RetryAfter == "" && rt.Turn == store.TurnBusy && rt.TurnID != "" {
		return rt.TurnID
	}
	if in.ContinuationActive && rt.Prompt != "" {
		return rt.Prompt
	}
	if rt.Turn == store.TurnBusy && rt.TurnID != "" && rt.TurnID != rt.Prompt {
		return rt.TurnID
	}
	return fmt.Sprintf("agy:%s:stop:%d", in.SessionID, now.UnixNano())
}

// lastAgyAssistantMessage reads the last PLANNER_RESPONSE entry with non-empty
// text content from an Antigravity transcript.jsonl file. If that entry marks
// content as truncated and a sibling transcript_full.jsonl exists, the matching
// line is read from transcript_full.jsonl.
func lastAgyAssistantMessage(path string) string {
	if path == "" {
		return ""
	}
	lineNo, content, truncated := scanAgyTranscript(path, -1)
	if truncated && filepath.Base(path) == "transcript.jsonl" {
		fullPath := filepath.Join(filepath.Dir(path), "transcript_full.jsonl")
		if _, fullContent, _ := scanAgyTranscript(fullPath, lineNo); fullContent != "" {
			return fullContent
		}
	}
	return content
}

type agyTranscriptEntry struct {
	Type            string   `json:"type"`
	Content         any      `json:"content"`
	TruncatedFields []string `json:"truncated_fields"`
}

// scanAgyTranscript scans path line by line. When targetLine >= 0, it reads
// only that 0-based line index; otherwise it returns the last PLANNER_RESPONSE
// entry with non-empty string content.
func scanAgyTranscript(path string, targetLine int) (lineNo int, content string, truncated bool) {
	f, err := os.Open(path)
	if err != nil {
		return -1, "", false
	}
	defer f.Close()
	r := bufio.NewReader(f)
	lineNo = -1
	for idx := 0; ; idx++ {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && (targetLine < 0 || idx == targetLine) {
			var entry agyTranscriptEntry
			if json.Unmarshal(line, &entry) == nil {
				switch entry.Type {
				case "USER_INPUT", "SYSTEM_MESSAGE":
					if targetLine < 0 {
						lineNo, content, truncated = -1, "", false
					}
				case "PLANNER_RESPONSE":
					if s, ok := entry.Content.(string); ok && strings.TrimSpace(s) != "" {
						lineNo = idx
						content = s
						truncated = slices.Contains(entry.TruncatedFields, "content")
					}
				}
			}
			if targetLine >= 0 && idx == targetLine {
				break
			}
		}
		if errors.Is(err, io.EOF) || err != nil {
			break
		}
	}
	return lineNo, content, truncated
}

// modelRequestHook handles Codex's PostModelRequest hook. On status == "failed",
// it records at most one non-waking note per turn without ending the turn.
func modelRequestHook(ctx context.Context, env Env, h hook, in hookInput) error {
	if in.Status != "failed" {
		clearTabTitleAPIErrorBestEffort(ctx, env, in.SessionID)
		return nil
	}
	actor := "hook:model-request:" + h.role + ":" + in.SessionID
	if in.PromptID != "" {
		actor += ":" + in.PromptID
	}
	body := fmt.Sprintf("%s: model request failed: %s", h.role, orUnknown(in.Error))
	if in.ErrorDetails != nil {
		details, ok := in.ErrorDetails.(string)
		if !ok {
			data, err := json.Marshal(in.ErrorDetails)
			if err != nil {
				return err
			}
			details = string(data)
		}
		body += "\nDetails: " + details
	}
	err := h.write(ctx, env, func(tx *store.Tx) error {
		if h.role == store.Meta {
			return nil
		}
		seen, err := tx.HasEventActor(actor)
		if err != nil || seen {
			return err
		}
		rt, err := tx.Turn(h.role)
		if err != nil {
			return err
		}
		m := store.Message{From: h.role, Kind: store.KindNote, Body: body, Wakes: false}
		if rt.Session == in.SessionID && rt.Ask != "" &&
			(in.PromptID == "" || rt.Prompt == in.PromptID) {
			ask, err := tx.Message(rt.Ask)
			if err != nil {
				return err
			}
			m.To, m.Re = ask.From, &ask.ID
		} else if m.To, err = tx.ParentOf(h.role); err != nil {
			return err
		}
		_, err = tx.Send(m, actor)
		return err
	})
	if err == nil {
		syncTabTitleBestEffort(ctx, env, in.SessionID, "APIError")
	}
	return err
}
