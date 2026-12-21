package cli

import (
	"strings"
	"testing"
)

func TestNudgeTextExplainsMailHandling(t *testing.T) {
	t.Parallel()
	if strings.Contains(nudgeText, "without running tools") || strings.Contains(nudgeText, "End this turn") {
		t.Fatalf("nudge text still tells the agent to stop: %q", nudgeText)
	}
	if !strings.Contains(nudgeText, "only makes room") {
		t.Fatalf("nudge text does not say it only makes room for mail: %q", nudgeText)
	}
	if !strings.Contains(nudgeText, "carry it out normally") || !strings.Contains(nudgeText, "using tools as needed") {
		t.Fatalf("nudge text does not say to carry out the mail normally: %q", nudgeText)
	}
	if !strings.HasPrefix(nudgeText, "📥 Herdarchy:") {
		t.Fatalf("nudge text missing leading inbox prefix: %q", nudgeText)
	}
	if isUserPrompt(nudgeText) {
		t.Fatalf("isUserPrompt treated nudgeText as human input: %q", nudgeText)
	}
}
