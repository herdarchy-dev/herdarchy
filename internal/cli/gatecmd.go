package cli

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// maxLiftBytes bounds the text the parser looks at; longer text keeps the
// regex result unchanged.
const maxLiftBytes = 16 << 10

type textSpan struct{ a, b int }

// parseSimple parses text that is exactly one simple command and nothing else:
// no list, pipe, background job, coprocess, group or function.
func parseSimple(text string) (*syntax.Stmt, *syntax.CallExpr, bool) {
	if len(text) > maxLiftBytes {
		return nil, nil, false
	}
	f, err := syntax.NewParser().Parse(strings.NewReader(text), "")
	if err != nil || len(f.Stmts) != 1 {
		return nil, nil, false
	}
	s := f.Stmts[0]
	call, ok := s.Cmd.(*syntax.CallExpr)
	if !ok || s.Background || s.Coprocess || s.Negated || len(call.Args) == 0 {
		return nil, nil, false
	}
	return s, call, true
}

// leadingCdCwd returns the directory selected by an exact leading `cd WORD &&`
// prefix at the head of a left-associative `&&` chain. The command text itself
// remains unchanged for all policy checks.
func leadingCdCwd(text, cwd string) string {
	if len(text) > maxLiftBytes {
		return cwd
	}
	f, err := syntax.NewParser().Parse(strings.NewReader(text), "")
	if err != nil || len(f.Stmts) != 1 {
		return cwd
	}
	stmt := f.Stmts[0]
	var cdStmt *syntax.Stmt
	for {
		if stmt == nil || stmt.Negated || stmt.Background || stmt.Coprocess || len(stmt.Redirs) != 0 {
			return cwd
		}
		chain, ok := stmt.Cmd.(*syntax.BinaryCmd)
		if !ok || chain.Op != syntax.AndStmt || containsCD(chain.Y) {
			return cwd
		}
		if plainCDStmt(chain.X) {
			cdStmt = chain.X
			break
		}
		stmt = chain.X
	}
	cd, ok := cdStmt.Cmd.(*syntax.CallExpr)
	if !ok {
		return cwd
	}
	dir, ok := plainWord(cd.Args[1])
	if !ok || strings.HasPrefix(dir, "-") {
		return cwd
	}
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(cwd, dir)
}

func plainCDStmt(stmt *syntax.Stmt) bool {
	if stmt == nil || stmt.Negated || stmt.Background || stmt.Coprocess || len(stmt.Redirs) != 0 {
		return false
	}
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Assigns) != 0 || len(call.Args) != 2 {
		return false
	}
	name, ok := plainWord(call.Args[0])
	if !ok || name != "cd" {
		return false
	}
	_, ok = plainWord(call.Args[1])
	return ok
}

func containsCD(node syntax.Node) bool {
	found := false
	syntax.Walk(node, func(node syntax.Node) bool {
		if call, ok := node.(*syntax.CallExpr); ok && len(call.Args) > 0 {
			if name, ok := plainWord(call.Args[0]); ok && name == "cd" {
				found = true
			}
		}
		return true
	})
	return found
}

// liftsRefusal reports whether a regex match of re can be dismissed: the whole
// text is one simple command from a small allowlist of commands that never run
// their input, and every match lies inside the body of a quoted-delimiter
// heredoc or inside one single-quoted argument. Everything else keeps the
// regex refusal.
func liftsRefusal(text string, re *regexp.Regexp) bool {
	s, call, ok := parseSimple(text)
	if !ok || len(call.Assigns) > 0 {
		return false
	}
	words := make([]string, len(call.Args))
	for i, w := range call.Args {
		if words[i], ok = plainWord(w); !ok {
			return false
		}
	}
	if !inertConsumer(words) {
		return false
	}
	span := func(n syntax.Node) textSpan { return textSpan{int(n.Pos().Offset()), int(n.End().Offset())} }
	var spans []textSpan
	for _, r := range s.Redirs {
		switch {
		case r.Op == syntax.Hdoc && r.N == nil && r.Hdoc != nil && literalParts(r.Hdoc.Parts):
			// Only 'WORD': other delimiter spellings can close early in a shell.
			if d, ok := r.Word.Parts[0].(*syntax.SglQuoted); !ok || len(r.Word.Parts) != 1 || d.Dollar || !reHeredocWord.MatchString(d.Value) {
				return false
			}
			spans = append(spans, span(r.Hdoc))
		case (r.Op == syntax.RdrOut || r.Op == syntax.AppOut) && r.N == nil:
			if _, ok := plainWord(r.Word); !ok {
				return false
			}
		default:
			return false
		}
	}
	for _, w := range call.Args[1:] {
		if _, single := w.Parts[0].(*syntax.SglQuoted); single && len(w.Parts) == 1 {
			spans = append(spans, span(w))
		}
	}
	for _, m := range re.FindAllStringIndex(text, -1) {
		p := m[0]
		for p < m[1] && strings.ContainsRune(" \t;&|\n", rune(text[p])) {
			p++
		}
		if !slices.ContainsFunc(spans, func(s textSpan) bool { return s.a <= p && m[1] <= s.b }) {
			return false
		}
	}
	return true
}

// inertConsumer reports whether the command never runs its stdin or arguments.
// The first word must be a bare name: no path, env, command or exec prefix.
func inertConsumer(w []string) bool {
	switch w[0] {
	case "cat", "echo", "grep":
		return true
	case "printf":
		return !slices.ContainsFunc(w[1:], func(a string) bool { return strings.HasPrefix(a, "-v") })
	case "rg":
		return !slices.ContainsFunc(w[1:], func(a string) bool {
			return strings.HasPrefix(a, "--pre") || strings.HasPrefix(a, "--hostname-bin") || a == "--search-zip" ||
				(strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "z"))
		})
	case "git":
		return len(w) > 1 && w[1] == "commit"
	case "gh":
		return len(w) > 2 && slices.Contains([]string{"pr", "issue", "release"}, w[1]) && slices.Contains([]string{"create", "edit", "comment"}, w[2])
	case "herdarchy":
		return len(w) > 2 && w[1] == "mail" && slices.Contains([]string{"send", "reply", "forward"}, w[2])
	}
	return false
}

var reHeredocWord = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// plainWord returns the text of a word that is one plain literal or one
// '...' string, which the shell reads exactly as written: no $'...' or $"...",
// no backslash, braces, glob characters or tilde.
func plainWord(w *syntax.Word) (string, bool) {
	if len(w.Parts) != 1 {
		return "", false
	}
	switch p := w.Parts[0].(type) {
	case *syntax.Lit:
		return p.Value, !strings.ContainsAny(p.Value, `{}*?[]~^\`)
	case *syntax.SglQuoted:
		return p.Value, !p.Dollar
	}
	return "", false
}

// resolveShellWord returns the value of a word made only of literals and
// quotes; any expansion makes it unresolved.
func resolveShellWord(w *syntax.Word) (string, bool) {
	if !literalParts(w.Parts) {
		return "", false
	}
	s, err := expand.Literal(&expand.Config{Env: expand.ListEnviron()}, w)
	return s, err == nil
}

func literalParts(parts []syntax.WordPart) bool {
	for _, p := range parts {
		switch p := p.(type) {
		case *syntax.Lit, *syntax.SglQuoted:
		case *syntax.DblQuoted:
			if !literalParts(p.Parts) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// matchHeadArg reads --match-head-commit from the top-level argument words of
// a single simple command; the last occurrence wins, as in gh. ok is false when
// the text is anything else, and the caller keeps the regex extraction.
func matchHeadArg(cmd string) (sha string, ok bool) {
	_, call, ok := parseSimple(cmd)
	if !ok {
		return "", false
	}
	for i, w := range call.Args {
		word, _ := resolveShellWord(w)
		if v, found := strings.CutPrefix(word, "--match-head-commit="); found {
			sha = v
		} else if word == "--match-head-commit" && i+1 < len(call.Args) {
			sha, _ = resolveShellWord(call.Args[i+1])
		}
	}
	return strings.TrimSpace(sha), true
}
