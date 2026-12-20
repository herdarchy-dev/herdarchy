package cli

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// The gate's regex rules on the raw text are the floor: whatever they refuse
// stays refused unless the parser proves every matched text is inert data.
// Data here means the body of a heredoc, or a quoted argument, that a command
// which never runs its input receives, with no other kind of command in its
// pipeline and with the whole text parsing into literal words. Evaluators
// (bash -c, eval, ssh, xargs, sudo, ...) are never listed: anything not on
// the allowlist keeps the regex refusal.

type gateCmd struct {
	name string
	args []string
}

type textSpan struct{ a, b int }

// inertSpans are byte ranges of the command text proven to be inert data.
type inertSpans []textSpan

func newInertSpans(text string) inertSpans {
	f, err := syntax.NewParser().Parse(strings.NewReader(text), "")
	if err != nil {
		return nil
	}
	var spans inertSpans
	tainted := map[*syntax.Stmt]bool{}
	syntax.Walk(f, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.CmdSubst:
			return false // its output flows to an unknown consumer
		case *syntax.BinaryCmd:
			if n.Op == syntax.Pipe || n.Op == syntax.PipeAll {
				taintPipeline(n, tainted)
			}
		case *syntax.Stmt:
			if !tainted[n] {
				spans = append(spans, stmtInertSpans(n)...)
			}
		}
		return true
	})
	return spans
}

func pipelineStmts(s *syntax.Stmt) []*syntax.Stmt {
	if b, ok := s.Cmd.(*syntax.BinaryCmd); ok && (b.Op == syntax.Pipe || b.Op == syntax.PipeAll) {
		return append(pipelineStmts(b.X), pipelineStmts(b.Y)...)
	}
	return []*syntax.Stmt{s}
}

// taintPipeline marks every member of a pipeline when one member is not a
// consumer that never runs its input (for example `| bash`).
func taintPipeline(b *syntax.BinaryCmd, tainted map[*syntax.Stmt]bool) {
	members := append(pipelineStmts(b.X), pipelineStmts(b.Y)...)
	for _, s := range members {
		if c, _, ok := stmtCmd(s); !ok || !c.consumer() {
			for _, m := range members {
				tainted[m] = true
			}
			return
		}
	}
}

// stmtCmd resolves a plain command whose words and redirect targets are all
// literals.
func stmtCmd(s *syntax.Stmt) (gateCmd, []*syntax.Word, bool) {
	call, ok := s.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 || len(call.Assigns) > 0 {
		return gateCmd{}, nil, false
	}
	for _, r := range s.Redirs {
		if r.Word != nil && !literalParts(r.Word.Parts) {
			return gateCmd{}, nil, false
		}
	}
	words := make([]string, len(call.Args))
	for i, w := range call.Args {
		var resolved bool
		if words[i], resolved = resolveShellWord(w); !resolved {
			return gateCmd{}, nil, false
		}
	}
	return gateCmd{name: path.Base(words[0]), args: words[1:]}, call.Args, true
}

func stmtInertSpans(s *syntax.Stmt) inertSpans {
	c, words, ok := stmtCmd(s)
	if !ok || !c.consumer() {
		return nil
	}
	var out inertSpans
	add := func(n syntax.Node) { out = append(out, textSpan{int(n.Pos().Offset()), int(n.End().Offset())}) }
	for _, r := range s.Redirs {
		switch {
		case (r.Op == syntax.Hdoc || r.Op == syntax.DashHdoc) && r.Hdoc != nil && literalParts(r.Hdoc.Parts):
			add(r.Hdoc)
		case r.Op == syntax.WordHdoc:
			add(r.Word)
		}
	}
	for i := 1; i < len(words); i++ {
		prev := ""
		if i >= 2 {
			prev = c.args[i-2]
		}
		if quotedWord(words[i]) && c.inertArg(prev) {
			add(words[i])
		}
	}
	return out
}

func quotedWord(w *syntax.Word) bool {
	return slices.ContainsFunc(w.Parts, func(p syntax.WordPart) bool {
		switch p.(type) {
		case *syntax.SglQuoted, *syntax.DblQuoted:
			return true
		}
		return false
	})
}

// consumer reports whether the command never runs its stdin or arguments.
func (c gateCmd) consumer() bool {
	switch c.name {
	case "cat", "tee", "printf", "echo", "grep":
		return true
	case "rg":
		return !slices.ContainsFunc(c.args, func(a string) bool {
			return strings.HasPrefix(a, "--pre") || strings.HasPrefix(a, "--hostname-bin")
		})
	case "git":
		sub := c.gitSub().args
		return len(sub) > 0 && (sub[0] == "commit" || sub[0] == "log")
	case "gh":
		return len(c.args) > 1 && slices.Contains([]string{"pr", "issue", "release"}, c.args[0])
	case "herdarchy":
		return len(c.args) > 1 && c.args[0] == "mail" && slices.Contains([]string{"send", "reply", "forward"}, c.args[1])
	}
	return false
}

// inertArg reports whether a quoted argument that follows word prev is data.
func (c gateCmd) inertArg(prev string) bool {
	switch c.name {
	case "git":
		if c.gitSub().args[0] == "log" {
			return prev == "--grep"
		}
		return prev == "--message" || (strings.HasPrefix(prev, "-") && !strings.HasPrefix(prev, "--") && strings.HasSuffix(prev, "m"))
	case "gh":
		return slices.Contains([]string{"--body", "-b", "--title", "-t", "--notes", "--message"}, prev)
	}
	return true
}

// gitSub drops leading -C and -c pairs of a git command.
func (c gateCmd) gitSub() gateCmd {
	args := c.args
	for len(args) >= 2 && (args[0] == "-C" || args[0] == "-c") {
		args = args[2:]
	}
	return gateCmd{name: c.name, args: args}
}

// covers reports whether every match of re in text lies inside inert data.
func (sp inertSpans) covers(text string, re *regexp.Regexp) bool {
	for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
		p := m[3] // first byte after the separator
		for p < m[1] && (text[p] == ' ' || text[p] == '\t') {
			p++
		}
		if !slices.ContainsFunc(sp, func(s textSpan) bool { return s.a <= p && m[1] <= s.b }) {
			return false
		}
	}
	return len(sp) > 0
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

// matchHeadArg reads --match-head-commit from the argument words of one
// command, so the flag inside another flag's value does not count. The last
// occurrence wins, as in gh. ok is false when the text does not parse.
func matchHeadArg(cmd string) (sha string, ok bool) {
	f, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err != nil {
		return "", false
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		call, isCall := n.(*syntax.CallExpr)
		if !isCall {
			return true
		}
		for i, w := range call.Args {
			word, _ := resolveShellWord(w)
			if v, found := strings.CutPrefix(word, "--match-head-commit="); found {
				sha = v
			} else if word == "--match-head-commit" && i+1 < len(call.Args) {
				sha, _ = resolveShellWord(call.Args[i+1])
			}
		}
		return true
	})
	return strings.TrimSpace(sha), true
}
