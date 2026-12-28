package cli

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/herdarchy-dev/herdarchy/internal/safefs"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// Mail longer than mailInlineLimit characters is written to a file in the
// mail directory of the state root, and only its first mailShownLimit
// characters are shown. Claude Code moves hook output over 10,000
// characters to a file of its own and shows 2,000.
const (
	mailInlineLimit = 9000
	mailShownLimit  = 8000
)

// backlogListed is the most open asks that the backlog line names, so that
// the line stays short however many asks wait.
const backlogListed = 5

// backlogText lists the open asks of role other than shown, with their
// senders, so that the agent sees what waits behind the ask of this turn.
func backlogText(s *store.Snapshot, role, shown string) (string, error) {
	open, err := s.OpenAsksForRole(role)
	if err != nil {
		return "", err
	}
	var others []string
	for i := range open {
		if open[i].ID != shown {
			others = append(others, fmt.Sprintf("%s from %s", open[i].ID, open[i].From))
		}
	}
	if len(others) == 0 {
		return "", nil
	}
	list := others
	if len(list) > backlogListed {
		list = list[:backlogListed]
	}
	text := fmt.Sprintf("\n\nOther open asks waiting (%d): %s", len(others), strings.Join(list, ", "))
	if more := len(others) - len(list); more > 0 {
		text += fmt.Sprintf(", and %d more", more)
	}
	return text + ".", nil
}

// filedOn tells the turn which ask its last message is filed on.
func filedOn(ask *store.Message) string {
	return fmt.Sprintf("The last message of this turn is filed on ask %s from %s. "+
		"Start its first or last line with DONE (finished; this answers the ask), "+
		"BLOCKED (cannot go on) or QUESTION (needs an answer).", ask.ID, ask.From)
}

var verdicts = []string{store.VerdictDone, store.VerdictBlocked, store.VerdictQuestion}

// verdictOf returns the verdict word that starts the last non-empty line of
// text, or else its first non-empty line, after any Markdown markers. It
// returns "" when neither line starts with one.
func verdictOf(text string) string {
	v, _ := verdictLine(text)
	return v
}

// verdictLine is verdictOf that also returns the line the verdict came from.
func verdictLine(text string) (string, string) {
	var lines []string
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return "", ""
	}
	for _, line := range []string{lines[len(lines)-1], lines[0]} {
		word := strings.TrimLeft(line, "*_`#>- \t")
		for _, v := range verdicts {
			rest, ok := strings.CutPrefix(word, v)
			if !ok {
				continue
			}
			r, _ := utf8.DecodeRuneInString(rest)
			if rest == "" || !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_') {
				if v == store.VerdictBlocked && negatedBlocked(rest) {
					continue
				}
				return v, line
			}
		}
	}
	return "", ""
}

func negatedBlocked(rest string) bool {
	rest = strings.TrimLeft(rest, " \t")
	lower := strings.ToLower(rest)
	for _, prefix := range []string{"is not", "was not", "not"} {
		if !strings.HasPrefix(lower, prefix) {
			continue
		}
		rest := lower[len(prefix):]
		if rest == "" {
			return true
		}
		r, _ := utf8.DecodeRuneInString(rest)
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			return true
		}
	}
	return strings.HasPrefix(rest, "では") || strings.HasPrefix(rest, "なし")
}

// deliverText renders msgs, oldest first, and says that the turn's last
// message is filed on held, when it is not nil. Body lines are indented, so
// that no body can pass for a message header. When the text is longer than
// mailInlineLimit characters, it is written in full to the mail directory
// of root, named after the first message, and only its start is returned.
func deliverText(root string, msgs []store.Message, held *store.Message) (string, error) {
	fullText := renderMailText(msgs, held, nil, nil)
	summaries, folded := foldProgressNotes(msgs)
	firstID := ""
	if len(msgs) != 0 {
		firstID = msgs[0].ID
	}
	if len(folded) == 0 {
		return deliverFullText(root, firstID, fullText)
	}

	text := renderMailText(msgs, held, summaries, folded)
	dir, err := store.PrivateDir(root, "mail")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, msgs[0].ID+".md")
	if err := safefs.WritePrivateFile(path, ".mail-*", []byte(fullText)); err != nil {
		return "", err
	}
	n := utf8.RuneCountInString(text)
	if n <= mailInlineLimit {
		return text + fmt.Sprintf("\n[The full, unfolded mail is in %s.]\n", path), nil
	}
	shown := []rune(text)[:mailShownLimit]
	return fmt.Sprintf(
		"%s\n\n[Cut at %d of %d characters. The full, unfolded mail is in %s.]\n",
		string(shown), mailShownLimit, n, path), nil
}

func deliverFullText(root, firstID, text string) (string, error) {
	n := utf8.RuneCountInString(text)
	if n <= mailInlineLimit {
		return text, nil
	}
	dir, err := store.PrivateDir(root, "mail")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, firstID+".md")
	if err := safefs.WritePrivateFile(path, ".mail-*", []byte(text)); err != nil {
		return "", err
	}
	shown := []rune(text)[:mailShownLimit]
	return fmt.Sprintf(
		"%s\n\n[Cut at %d of %d characters. The full mail is in %s.]\n",
		string(shown), mailShownLimit, n, path), nil
}

// foldProgressNotes hides every eligible note except the newest for each
// sender and task, returning its summary at the newest note's position.
func foldProgressNotes(msgs []store.Message) (map[int]string, map[int]bool) {
	type key struct{ sender, task string }
	groups := make(map[key][]int)
	for i, m := range msgs {
		if m.Kind == store.KindNote && m.TaskID != "" && verdictOf(m.Body) != store.VerdictQuestion {
			k := key{m.From, m.TaskID}
			groups[k] = append(groups[k], i)
		}
	}
	summaries, folded := make(map[int]string), make(map[int]bool)
	for _, indices := range groups {
		if len(indices) < 2 {
			continue
		}
		ids := make([]string, 0, len(indices)-1)
		for _, i := range indices[:len(indices)-1] {
			folded[i] = true
			ids = append(ids, msgs[i].ID)
		}
		latest := indices[len(indices)-1]
		n := len(ids)
		noteWord := "notes"
		if n == 1 {
			noteWord = "note"
		}
		summaries[latest] = fmt.Sprintf("Folded %d older %s (IDs: %s).", n, noteWord, strings.Join(ids, ", "))
	}
	return summaries, folded
}

func renderMailText(msgs []store.Message, held *store.Message, summaries map[int]string, folded map[int]bool) string {
	var b strings.Builder
	fmt.Fprintf(&b,
		"Herdarchy mail: %d message(s), oldest first. Each starts with a line "+
			"\"--- KIND ID from SENDER\"; its body lines are indented by two spaces.\n",
		len(msgs))
	if held != nil {
		b.WriteString(filedOn(held) + " Other asks are shown one at a time, after this one.\n")
	}
	for i, m := range msgs {
		if folded[i] {
			continue
		}
		if summary := summaries[i]; summary != "" {
			b.WriteString("\n" + summary + "\n")
		}
		fmt.Fprintf(&b, "\n--- %s %s from %s", m.Kind, m.ID, m.From)
		if m.Re != nil {
			fmt.Fprintf(&b, ", re %s", *m.Re)
		}
		if m.TaskID != "" {
			fmt.Fprintf(&b, ", task %s", m.TaskID)
		}
		if m.Due != nil {
			fmt.Fprintf(&b, ", due %s", store.Stamp(*m.Due))
		}
		fmt.Fprintf(&b, ", sent %s\n", store.Stamp(m.SentAt))
		for line := range strings.Lines(m.Body) {
			b.WriteString("  " + strings.TrimSuffix(line, "\n") + "\n")
		}
	}
	return b.String()
}
