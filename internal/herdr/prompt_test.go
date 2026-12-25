package herdr

import (
	"strings"
	"testing"
)

func TestClaudeRetryEmptyInput(t *testing.T) {
	rule := strings.Repeat("─", 12)
	cases := []struct {
		pane string
		want bool
	}{{rule + "\n❯ \n" + rule, true}, {rule + "\n❯ \x1b[2mAsk...\x1b[0m\n" + rule, true}, {rule + "\n❯ continue\n" + rule, false}, {rule + "\n❯ \ncontinued\n" + rule, false}, {"╭──────────╮\n❯ Choose\n╰──────────╯", false}}
	for _, tc := range cases {
		if got := EmptyInputForRetry("claude", tc.pane); got != tc.want {
			t.Errorf("got %v, want %v", got, tc.want)
		}
	}
}
