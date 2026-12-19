// Package lint provides deterministic outbound text quality and confidentiality
// checks for PR descriptions, commit messages, and user-facing reports.
package lint

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

// Finding describes one deterministic lint violation.
type Finding struct {
	Rule    string `json:"rule"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

// Options configures CheckText.
type Options struct {
	// BaseDir, when non-empty, resolves relative Markdown links ([text](./path)
	// or [text](../path)) and reports missing files.
	BaseDir string
	// DenylistFile, when non-empty, loads newline-delimited forbidden terms
	// (plain case-insensitive substrings, or "re:<pattern>" regexes). If set
	// and unreadable, CheckText fails closed with a denylist_error finding.
	DenylistFile string
	// CheckHardWrap flags accidental mid-sentence hard line breaks inside prose.
	CheckHardWrap bool
}

var (
	reRelativeLink = regexp.MustCompile(`\[[^\]]+\]\((\.\.?/[^)\s#]+)(?:#[^)\s]*)?\)`)
	reListPrefix   = regexp.MustCompile(`^\s*([-*+]|\d+[.)])\s+`)
	rePaneID       = regexp.MustCompile(`\bw\d+:p\d+\b`)
	reTableSepCell = regexp.MustCompile(`^:?-{1,}:?$`)
)

// CheckText inspects text for broken Markdown tables, unresolved relative links,
// leaked internal pane IDs, accidental mid-sentence hard wraps, and private
// denylist terms.
func CheckText(text string, opts Options) []Finding {
	var findings []Finding
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")

	// 1. Private denylist check (fail closed if configured but unreadable).
	if df := strings.TrimSpace(opts.DenylistFile); df != "" {
		terms, regexes, err := loadDenylist(df)
		if err != nil {
			findings = append(findings, Finding{
				Rule:    "denylist_error",
				Message: fmt.Sprintf("cannot load denylist_file %s: %v", df, err),
			})
		} else {
			for i, line := range lines {
				lower := strings.ToLower(line)
				for _, term := range terms {
					if strings.Contains(lower, term) {
						findings = append(findings, Finding{
							Rule:    "denylist_match",
							Line:    i + 1,
							Message: fmt.Sprintf("line %d matches configured denylist term", i+1),
						})
					}
				}
				for _, re := range regexes {
					if re.MatchString(line) {
						findings = append(findings, Finding{
							Rule:    "denylist_match",
							Line:    i + 1,
							Message: fmt.Sprintf("line %d matches configured denylist pattern", i+1),
						})
					}
				}
			}
		}
	}

	// Track fenced code blocks so we don't lint code samples as prose/tables.
	inFence := false
	var fenceChar byte
	fenceLen := 0
	inTable := false
	tableCols := 0
	tableHeaderLine := 0
	tableHasSep := false

	flushTable := func() {
		if inTable && !tableHasSep {
			findings = append(findings, Finding{
				Rule:    "broken_table",
				Line:    tableHeaderLine,
				Message: fmt.Sprintf("Markdown table starting at line %d is missing a separator row (|---|---|)", tableHeaderLine),
			})
		}
		inTable = false
		tableCols = 0
		tableHeaderLine = 0
		tableHasSep = false
	}

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inFence {
			if ch, n, ok := parseFenceOpen(trimmed); ok {
				flushTable()
				inFence = true
				fenceChar = ch
				fenceLen = n
				continue
			}
		} else {
			if isFenceClose(trimmed, fenceChar, fenceLen) {
				inFence = false
				fenceChar = 0
				fenceLen = 0
			}
			continue
		}

		// 2. Broken Markdown table check.
		if isTableRow(trimmed) {
			cols := splitTableCells(trimmed)
			if !inTable {
				inTable = true
				tableCols = len(cols)
				tableHeaderLine = i + 1
				tableHasSep = false
			} else {
				if len(cols) != tableCols {
					findings = append(findings, Finding{
						Rule:    "broken_table",
						Line:    i + 1,
						Message: fmt.Sprintf("table row at line %d has %d columns, expected %d", i+1, len(cols), tableCols),
					})
				}
				if i+1 == tableHeaderLine+1 && isTableSeparator(cols) {
					tableHasSep = true
				}
			}
		} else {
			flushTable()
		}

		// 3. Unresolved relative file links when BaseDir is set.
		if opts.BaseDir != "" {
			for _, m := range reRelativeLink.FindAllStringSubmatch(line, -1) {
				rel := m[1]
				target := filepath.Join(opts.BaseDir, filepath.FromSlash(rel))
				if _, err := os.Stat(target); err != nil {
					findings = append(findings, Finding{
						Rule:    "unresolved_link",
						Line:    i + 1,
						Message: fmt.Sprintf("relative link %q at line %d does not exist under %s", rel, i+1, opts.BaseDir),
					})
				}
			}
		}

		// 4. Internal herdr pane ID leak in outbound text.
		if loc := rePaneID.FindString(line); loc != "" {
			findings = append(findings, Finding{
				Rule:    "internal_id",
				Line:    i + 1,
				Message: fmt.Sprintf("internal pane ID %q found at line %d; replace with a plain description", loc, i+1),
			})
		}

		// 5. Mid-sentence hard wrap check inside prose paragraphs.
		if opts.CheckHardWrap && i+1 < len(lines) {
			next := strings.TrimSpace(lines[i+1])
			if isHardWrap(line, trimmed, next) {
				findings = append(findings, Finding{
					Rule:    "hard_line_break",
					Line:    i + 1,
					Message: fmt.Sprintf("line %d appears hard-wrapped mid-sentence inside a paragraph", i+1),
				})
			}
		}
	}
	flushTable()
	return findings
}

func loadDenylist(path string) (terms []string, regexes []*regexp.Regexp, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		if strings.HasPrefix(s, "re:") {
			pat := strings.TrimSpace(strings.TrimPrefix(s, "re:"))
			if pat == "" {
				return nil, nil, fmt.Errorf("empty regex pattern after re:")
			}
			re, rerr := regexp.Compile(pat)
			if rerr != nil {
				return nil, nil, fmt.Errorf("invalid regex %q: %w", pat, rerr)
			}
			regexes = append(regexes, re)
			continue
		}
		terms = append(terms, strings.ToLower(s))
	}
	return terms, regexes, nil
}

func parseFenceOpen(trimmed string) (byte, int, bool) {
	if len(trimmed) < 3 {
		return 0, 0, false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	rest := trimmed[n:]
	// CommonMark: backtick fence info strings cannot contain backticks.
	// This also prevents inline spans like ```foo``` from opening a fence.
	if ch == '`' && strings.ContainsRune(rest, '`') {
		return 0, 0, false
	}
	return ch, n, true
}

func isFenceClose(trimmed string, fenceChar byte, fenceLen int) bool {
	if len(trimmed) < fenceLen || trimmed[0] != fenceChar {
		return false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == fenceChar {
		n++
	}
	if n < fenceLen {
		return false
	}
	return strings.TrimSpace(trimmed[n:]) == ""
}

func isTableRow(trimmed string) bool {
	return strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") && strings.Count(trimmed, "|") >= 2
}

func splitTableCells(trimmed string) []string {
	inner := strings.TrimSuffix(strings.TrimPrefix(trimmed, "|"), "|")
	var parts []string
	var cur strings.Builder
	inCode := false
	escaped := false
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if escaped {
			cur.WriteByte(c)
			escaped = false
			continue
		}
		if c == '\\' {
			cur.WriteByte(c)
			escaped = true
			continue
		}
		if c == '`' {
			inCode = !inCode
			cur.WriteByte(c)
			continue
		}
		if c == '|' && !inCode {
			parts = append(parts, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(c)
	}
	parts = append(parts, strings.TrimSpace(cur.String()))
	return parts
}

func isTableSeparator(cells []string) bool {
	if len(cells) == 0 {
		return false
	}
	for _, c := range cells {
		if !reTableSepCell.MatchString(c) {
			return false
		}
	}
	return true
}

func isStructuralLine(trimmed string) bool {
	if trimmed == "" {
		return true
	}
	if strings.HasPrefix(trimmed, "#") ||
		strings.HasPrefix(trimmed, ">") ||
		strings.HasPrefix(trimmed, "|") ||
		strings.HasPrefix(trimmed, "---") ||
		strings.HasPrefix(trimmed, "```") ||
		strings.HasPrefix(trimmed, "~~~") ||
		reListPrefix.MatchString(trimmed) {
		return true
	}
	return false
}

func isHardWrap(rawLine, trimmed, nextTrimmed string) bool {
	if isStructuralLine(trimmed) || isStructuralLine(nextTrimmed) {
		return false
	}
	// Intentional Markdown hard break (two trailing spaces or trailing backslash).
	if strings.HasSuffix(rawLine, "  ") || strings.HasSuffix(trimmed, `\`) {
		return false
	}
	// Do not flag lines ending with sentence-ending punctuation or colon/brackets.
	runes := []rune(trimmed)
	if len(runes) < 20 {
		return false
	}
	last := runes[len(runes)-1]
	switch last {
	case '.', '!', '?', ':', ';', '。', '！', '？', '：', '）', ')', ']', '」', '』', '"', '\'', '`':
		return false
	}
	// Only flag when line ends with a letter/ideograph/comma/middle-of-sentence rune.
	return unicode.IsLetter(last) || unicode.IsDigit(last) || last == ',' || last == '、'
}
