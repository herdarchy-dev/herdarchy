package cli

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// gateCmd is one simple command that a shell would run: its base name, with
// assignment, env, command and exec prefixes removed, and its resolved
// arguments. A word that cannot be resolved to a literal is a NUL byte.
type gateCmd struct {
	name string
	args []string
}

// gateMatcher finds the commands a shell text would run. Text it cannot
// resolve (a parse error, an expansion in command position, a script nested
// too deep) goes to fallback and is checked with the regex rules on raw text,
// so it is never let through more easily than a plain regex scan.
type gateMatcher struct {
	cmds     []gateCmd
	fallback []string
}

const (
	gateMaxDepth = 4
	gateHeadLen  = 6 // words that must resolve: prefixes, command and subcommands
)

var (
	reShellAssign = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	gateShells    = []string{"bash", "sh", "zsh", "dash", "ksh"}
)

func newGateMatcher(text string) gateMatcher {
	var m gateMatcher
	m.scan(text, 0)
	return m
}

// scan walks the commands in text, including command substitutions, subshells
// and unquoted heredoc bodies. Quoted strings, comments and heredoc bodies fed
// to non-shell commands are data and never become commands.
func (m *gateMatcher) scan(text string, depth int) {
	f, err := syntax.NewParser().Parse(strings.NewReader(text), "")
	if err != nil || depth > gateMaxDepth {
		m.fallback = append(m.fallback, text)
		return
	}
	src := func(n syntax.Node) string {
		a, b := int(n.Pos().Offset()), int(n.End().Offset())
		if a > b || b > len(text) {
			return text
		}
		return text[a:b]
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.CallExpr:
			if c, ok := m.add(n, src(n)); ok {
				m.runsScript(c, src(n), depth)
			}
		case *syntax.Stmt:
			m.feedsShell(n, src, depth)
		}
		return true
	})
}

// gateCallCmd resolves a call; headOK is false when a head word is unresolved.
func gateCallCmd(call *syntax.CallExpr) (c gateCmd, ok, headOK bool) {
	words := make([]string, len(call.Args))
	headOK = true
	for i, w := range call.Args {
		s, resolved := resolveShellWord(w)
		words[i] = s
		if !resolved && i < gateHeadLen {
			headOK = false
		}
	}
	c, ok = normalizeGateCmd(words)
	return c, ok, headOK
}

func (m *gateMatcher) add(call *syntax.CallExpr, raw string) (gateCmd, bool) {
	c, ok, headOK := gateCallCmd(call)
	if !headOK {
		m.fallback = append(m.fallback, raw)
		return gateCmd{}, false
	}
	if ok {
		m.cmds = append(m.cmds, c)
	}
	return c, ok
}

// runsScript parses the script argument of evaluators: shell -c, eval and ssh.
func (m *gateMatcher) runsScript(c gateCmd, raw string, depth int) {
	var scripts []string
	switch {
	case slices.Contains(gateShells, c.name):
		for i, a := range c.args {
			if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c") && i+1 < len(c.args) {
				scripts = append(scripts, c.args[i+1])
				break
			}
		}
	case c.name == "eval":
		scripts = append(scripts, strings.Join(c.args, " "))
	case c.name == "ssh":
		for i, a := range c.args {
			if !strings.HasPrefix(a, "-") {
				scripts = append(scripts, strings.Join(c.args[i:], " "))
			}
		}
	}
	for _, s := range scripts {
		if strings.ContainsRune(s, 0) {
			m.fallback = append(m.fallback, raw)
			return
		}
		m.scan(s, depth+1)
	}
}

// feedsShell parses a heredoc or here-string body when the command reads it as
// a script, even with a quoted delimiter.
func (m *gateMatcher) feedsShell(s *syntax.Stmt, src func(syntax.Node) string, depth int) {
	call, ok := s.Cmd.(*syntax.CallExpr)
	if !ok {
		return
	}
	c, ok, headOK := gateCallCmd(call)
	if !ok || !headOK || !(slices.Contains(gateShells, c.name) || c.name == "ssh") {
		return
	}
	for _, r := range s.Redirs {
		var w *syntax.Word
		switch r.Op {
		case syntax.Hdoc, syntax.DashHdoc:
			w = r.Hdoc
		case syntax.WordHdoc:
			w = r.Word
		}
		if w == nil || len(w.Parts) == 0 {
			continue
		}
		body, resolved := resolveShellWord(w)
		if lit, isLit := w.Parts[0].(*syntax.Lit); isLit && len(w.Parts) == 1 && r.Op != syntax.WordHdoc {
			body, resolved = lit.Value, true
		}
		if !resolved {
			m.fallback = append(m.fallback, src(w))
			continue
		}
		m.scan(body, depth+1)
	}
}

// resolveShellWord returns the value the shell gives a word made only of
// literals and quotes (backslashes and $'...' resolved). Any expansion makes
// the word unresolved and the result a NUL byte.
func resolveShellWord(w *syntax.Word) (string, bool) {
	if !literalParts(w.Parts) {
		return "\x00", false
	}
	s, err := expand.Literal(&expand.Config{Env: expand.ListEnviron()}, w)
	if err != nil {
		return "\x00", false
	}
	return s, true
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

func normalizeGateCmd(argv []string) (gateCmd, bool) {
	for len(argv) > 0 {
		switch path.Base(argv[0]) {
		case "env":
			i := 1
			for i < len(argv) && (strings.HasPrefix(argv[i], "-") || reShellAssign.MatchString(argv[i])) {
				if slices.Contains([]string{"-u", "--unset", "-C", "--chdir", "-S"}, argv[i]) {
					i++
				}
				i++
			}
			argv = argv[min(i, len(argv)):]
		case "command", "exec":
			i := 1
			for i < len(argv) && strings.HasPrefix(argv[i], "-") {
				i++
			}
			argv = argv[i:]
		default:
			return gateCmd{name: path.Base(argv[0]), args: argv[1:]}, true
		}
	}
	return gateCmd{}, false
}

func (c gateCmd) is(name string, sub ...string) bool {
	return c.name == name && len(c.args) >= len(sub) && slices.Equal(c.args[:len(sub)], sub)
}

// gitSub drops leading -C and -c pairs of a git command.
func (c gateCmd) gitSub() gateCmd {
	args := c.args
	for len(args) >= 2 && (args[0] == "-C" || args[0] == "-c") {
		args = args[2:]
	}
	return gateCmd{name: c.name, args: args}
}

func isHerdrAgentStart(c gateCmd) bool { return c.is("herdr", "agent", "start") }
func isGitWorktreeAdd(c gateCmd) bool {
	return c.name == "git" && c.gitSub().is("git", "worktree", "add")
}
func isGHPRMerge(c gateCmd) bool { return c.is("gh", "pr", "merge") }

// match reports whether a parsed command satisfies pred or any fallback text
// matches the regex.
func (m gateMatcher) match(re *regexp.Regexp, pred func(gateCmd) bool) bool {
	return slices.ContainsFunc(m.cmds, pred) || slices.ContainsFunc(m.fallback, re.MatchString)
}

// segments returns the text of each matching command, for flag extraction.
func (m gateMatcher) segments(re *regexp.Regexp, pred func(gateCmd) bool) []string {
	var out []string
	for _, c := range m.cmds {
		if pred(c) {
			out = append(out, strings.Join(append([]string{c.name}, c.args...), " "))
		}
	}
	for _, text := range m.fallback {
		for _, seg := range reCmdSplit.Split(text, -1) {
			if re.MatchString(seg) {
				out = append(out, seg)
			}
		}
	}
	return out
}
