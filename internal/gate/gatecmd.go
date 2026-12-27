package gate

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// MaxLiftBytes bounds the text the parser looks at; longer text keeps the
// regex result unchanged.
const MaxLiftBytes = 16 << 10

type textSpan struct{ a, b int }

const maxShellCommandDepth = 24

func RefusesHerdrPaneRunAgent(text string) bool { return shellTextHasAgent(text, 0, false) }

type worktreeState struct {
	home, cwd string
}

func RefusesGitWorktreeRemove(text, home, cwd string) bool {
	f, err := syntax.NewParser().Parse(strings.NewReader(text), "")
	if err != nil {
		return false
	}
	if !filepath.IsAbs(cwd) {
		cwd = ""
	}
	if home != "" && !filepath.IsAbs(home) {
		home = worktreePath(home, cwd)
	}
	s := worktreeState{home: home, cwd: cwd}
	return refusesWorktreeStmts(f.Stmts, &s)
}

func refusesWorktreeStmts(stmts []*syntax.Stmt, s *worktreeState) bool {
	for _, stmt := range stmts {
		if refusesWorktreeStmt(stmt, s) {
			return true
		}
	}
	return false
}

func refusesWorktreeStmt(stmt *syntax.Stmt, s *worktreeState) bool {
	if b, ok := stmt.Cmd.(*syntax.BinaryCmd); ok {
		if b.Op == syntax.AndStmt {
			return refusesWorktreeStmt(b.X, s) || refusesWorktreeStmt(b.Y, s)
		}
		left, right := *s, *s
		if refusesWorktreeStmt(b.X, &left) || refusesWorktreeStmt(b.Y, &right) {
			return true
		}
		if left.cwd != right.cwd {
			left.cwd = ""
		}
		s.cwd = left.cwd
		return false
	}
	if stmt.Background || stmt.Coprocess || stmt.Negated {
		local := *s
		return refusesWorktreeCommand(stmt.Cmd, &local)
	}
	return refusesWorktreeCommand(stmt.Cmd, s)
}

func refusesWorktreeCommand(cmd syntax.Command, s *worktreeState) bool {
	switch c := cmd.(type) {
	case *syntax.CallExpr:
		if len(c.Args) > 0 && wordIs(c.Args[0], "cd") {
			if len(c.Args) == 1 {
				s.cwd = s.home
			} else if len(c.Args) == 2 && !wordIs(c.Args[1], "-") {
				if dir, ok := worktreeWord(c.Args[1], s.home); ok {
					s.cwd = worktreePath(dir, s.cwd)
				} else {
					s.cwd = ""
				}
			} else {
				s.cwd = ""
			}
		}
	}
	root, found := cmd.(*syntax.CallExpr)
	syntax.Walk(cmd, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.CmdSubst:
			local := *s
			found = refusesWorktreeStmts(n.Stmts, &local)
			return false
		case *syntax.CallExpr:
			local := *s
			if n != root {
				local.cwd = ""
			}
			found = refusesWorktreeCall(n, &local)
		}
		return !found
	})
	return found
}

func refusesWorktreeCall(call *syntax.CallExpr, s *worktreeState) bool {
	local := *s
	local.home = worktreeCallHome(call.Assigns, s.home, s.cwd)
	args := unwrapShellWrappers(call.Args, &local)
	if len(args) == 0 {
		return false
	}
	name, ok := resolveShellWord(args[0])
	return ok && filepath.Base(name) == "git" && refusesGitWorktreeArgs(args[1:], local.home, local.cwd)
}

func worktreeCallHome(assigns []*syntax.Assign, home, cwd string) string {
	for _, a := range assigns {
		if a.Name == nil || a.Name.Value != "HOME" {
			continue
		}
		if a.Value == nil || a.Array != nil || a.Index != nil || a.Append {
			return ""
		}
		value, ok := worktreeWord(a.Value, home)
		if !ok || value == "" {
			return ""
		}
		home = worktreePath(value, cwd)
	}
	return home
}

func worktreeWord(word *syntax.Word, home string) (string, bool) {
	if !staticWorktreeParts(word.Parts, home, false) {
		return "", false
	}
	value, err := expand.Literal(&expand.Config{Env: expand.ListEnviron("HOME=" + home), NoUnset: true}, word)
	return value, err == nil
}

func staticWorktreeParts(parts []syntax.WordPart, home string, quoted bool) bool {
	for _, part := range parts {
		switch p := part.(type) {
		case *syntax.Lit:
			if !quoted && (hasUnescapedGlob(p.Value) || strings.HasPrefix(p.Value, "~") && (home == "" || len(p.Value) > 1 && p.Value[1] != '/')) {
				return false
			}
		case *syntax.SglQuoted:
		case *syntax.DblQuoted:
			if !staticWorktreeParts(p.Parts, home, true) {
				return false
			}
		case *syntax.ParamExp:
			if !quoted || home == "" || p.Param == nil || p.Param.Value != "HOME" || p.Index != nil || p.NestedParam != nil {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func hasUnescapedGlob(value string) bool {
	for i := 0; i < len(value); i++ {
		switch value[i] {
		case '\\':
			i++
		case '*', '?':
			return true
		case '[':
			for j := i + 1; j < len(value); j++ {
				if value[j] == '\\' {
					j++
				} else if value[j] == ']' {
					return true
				}
			}
		}
	}
	return false
}

func worktreePath(path, cwd string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	if cwd == "" {
		return ""
	}
	return filepath.Clean(filepath.Join(cwd, path))
}

func refusesGitWorktreeArgs(args []*syntax.Word, home, cwd string) bool {
	i, gitCwd := 0, cwd
	for i < len(args) {
		arg, ok := worktreeWord(args[i], home)
		if ok && arg == "worktree" {
			break
		}
		if !ok {
			arg = leadingShellLiteral(args[i])
		}
		switch {
		case arg == "-C":
			if ok && i+1 < len(args) {
				dir, resolved := worktreeWord(args[i+1], home)
				if resolved {
					gitCwd = worktreePath(dir, gitCwd)
				} else {
					gitCwd = ""
				}
				i += 2
			} else {
				gitCwd, i = "", i+1
			}
		case strings.HasPrefix(arg, "-C") && len(arg) > 2:
			if ok {
				gitCwd = worktreePath(strings.TrimPrefix(arg[2:], "="), gitCwd)
			} else {
				gitCwd = ""
			}
			i++
		case arg == "-c" && ok || gitValueFlag(arg) && !strings.Contains(arg, "="):
			i += 2
		case strings.HasPrefix(arg, "-c") && len(arg) > 2 || gitValueFlag(arg) || strings.HasPrefix(arg, "-"):
			i++
		default:
			return false
		}
	}
	if i+1 >= len(args) {
		return false
	}
	verb, ok := worktreeWord(args[i+1], home)
	if !ok || verb != "remove" {
		return false
	}
	i += 2
	for i < len(args) {
		arg, ok := worktreeWord(args[i], home)
		if !ok {
			return true
		}
		if arg == "--" {
			i++
			break
		}
		if !strings.HasPrefix(arg, "-") {
			break
		}
		i++
	}
	if i >= len(args) {
		return true
	}
	target, ok := worktreeWord(args[i], home)
	path := worktreePath(target, gitCwd)
	if !ok || path == "" {
		return true
	}
	for _, root := range []string{"/.herdr/worktrees", filepath.Join(home, ".herdr", "worktrees")} {
		root = filepath.Clean(root)
		if path == root || strings.HasPrefix(path, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func gitValueFlag(arg string) bool {
	name, _, _ := strings.Cut(arg, "=")
	return slices.Contains(gitValueFlags[:], name)
}

var gitValueFlags = [...]string{"--git-dir", "--work-tree", "--namespace", "--super-prefix", "--exec-path", "--config-env", "--attr-source"}

func shellTextHasAgent(text string, depth int, commandPayload bool) bool {
	if depth > maxShellCommandDepth {
		return true
	}
	f, err := syntax.NewParser().Parse(strings.NewReader(text), "")
	if err != nil {
		return false
	}
	found := false
	syntax.Walk(f, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if ok && (herdrPaneRunLaunchesAgent(call.Args, depth) || commandPayload && commandLaunchesAgent(call.Args, depth)) {
			found = true
			return false
		}
		return !found
	})
	return found
}

func herdrPaneRunLaunchesAgent(args []*syntax.Word, depth int) bool {
	args = unwrapShellWrappers(args, &worktreeState{})
	if len(args) == 0 {
		return false
	}
	name, ok := resolveShellWord(args[0])
	if !ok || filepath.Base(name) != "herdr" {
		return false
	}
	i := skipShellFlags(args, 1, true)
	if i >= len(args) || !wordIs(args[i], "pane") {
		return false
	}
	i = skipShellFlags(args, i+1, false)
	if i >= len(args) || !wordIs(args[i], "run") {
		return false
	}
	i = skipShellFlags(args, i+1, false) // options, then PANE_ID
	if i >= len(args) {
		return false
	}
	i++
	if i < len(args) && wordIs(args[i], "--") {
		i++
	}
	if i >= len(args) {
		return false
	}
	if len(args[i:]) == 1 {
		command, ok := resolveShellWord(args[i])
		return ok && shellTextHasAgent(command, depth+1, true)
	}
	return commandLaunchesAgent(args[i:], depth)
}

func skipShellFlags(args []*syntax.Word, i int, herdr bool) int {
	for i < len(args) {
		arg, ok := resolveShellWord(args[i])
		if !ok || !strings.HasPrefix(arg, "-") {
			return i
		}
		if arg == "--" {
			return i + 1
		}
		name, _, hasValue := strings.Cut(arg, "=")
		if herdr && !hasValue && (name == "--session" || name == "--machine" || name == "--remote" || name == "--remote-keybindings") {
			i += 2
		} else {
			i++
		}
	}
	return i
}

func wordIs(word *syntax.Word, value string) bool {
	got, ok := resolveShellWord(word)
	return ok && got == value
}

func commandLaunchesAgent(args []*syntax.Word, depth int) bool {
	args = unwrapShellWrappers(args, &worktreeState{})
	if len(args) == 0 {
		return false
	}
	name, ok := resolveShellWord(args[0])
	if !ok {
		return false
	}
	base := filepath.Base(name)
	if base == "agy" || base == "codex" || base == "claude" || strings.HasPrefix(base, "agy-") && len(base) > 4 {
		return true
	}
	if base == "sh" || base == "bash" || base == "zsh" {
		for i := 1; i+1 < len(args); i++ {
			flag, ok := resolveShellWord(args[i])
			if !ok || flag == "--" || !strings.HasPrefix(flag, "-") {
				break
			}
			if !strings.HasPrefix(flag, "--") && strings.Contains(flag[1:], "c") {
				command, ok := resolveShellWord(args[i+1])
				return ok && shellTextHasAgent(command, depth+1, true)
			}
		}
	}
	return false
}

func unwrapShellWrappers(args []*syntax.Word, s *worktreeState) []*syntax.Word {
	for depth := 0; depth < 16 && len(args) > 0; depth++ {
		word, ok := resolveShellWord(args[0])
		if ok && isShellAssignment(word) || !ok && isShellAssignment(leadingShellLiteral(args[0])) {
			args = args[1:]
			continue
		}
		if !ok {
			return args
		}
		base := filepath.Base(word)
		if base == "env" {
			i, options := 1, true
			for i < len(args) {
				arg, literal := resolveShellWord(args[i])
				if !literal && isShellAssignment(leadingShellLiteral(args[i])) {
					if strings.HasPrefix(leadingShellLiteral(args[i]), "HOME=") {
						s.home = worktreeHomeFromAssignment(args[i], s.home, s.cwd)
					}
					i++
					continue
				}
				if !literal {
					if strings.HasPrefix(leadingShellLiteral(args[i]), "--chdir=") {
						worktreeWrapperDir(s, args[i], "--chdir=")
						i++
						continue
					}
					break
				}
				if arg == "--" {
					i++
					options = false
				} else if isShellAssignment(arg) {
					if strings.HasPrefix(arg, "HOME=") {
						s.home = worktreeHomeFromAssignment(args[i], s.home, s.cwd)
					}
					i++
				} else if options && (arg == "-C" || arg == "--chdir") {
					if i+1 < len(args) {
						worktreeWrapperDir(s, args[i+1], "")
					}
					i += 2
				} else if options && strings.HasPrefix(arg, "--chdir=") {
					worktreeWrapperDir(s, args[i], "--chdir=")
					i++
				} else if options && strings.HasPrefix(arg, "-") {
					if arg == "-u" || arg == "--unset" || arg == "-S" || arg == "--split-string" {
						i += 2
					} else {
						i++
					}
				} else {
					break
				}
				if i > len(args) {
					return nil
				}
			}
			args = args[i:]
			continue
		}
		if base == "sudo" {
			i := 1
			for i < len(args) {
				arg, ok := resolveShellWord(args[i])
				if !ok {
					arg = leadingShellLiteral(args[i])
				}
				if arg == "-D" || arg == "--chdir" {
					if !ok || i+1 >= len(args) {
						s.cwd = ""
					} else {
						worktreeWrapperDir(s, args[i+1], "")
					}
					i = min(i+2, len(args))
				} else if strings.HasPrefix(arg, "-D") || strings.HasPrefix(arg, "--chdir=") {
					prefix := "-D"
					if strings.HasPrefix(arg, "--chdir=") {
						prefix = "--chdir="
					}
					worktreeWrapperDir(s, args[i], prefix)
					i++
				} else if !ok {
					break
				} else if arg == "--" {
					i++
					break
				} else if arg == "-u" || arg == "-g" || arg == "-h" || arg == "-p" || arg == "-C" || arg == "--user" || arg == "--group" || arg == "--host" || arg == "--prompt" {
					i = min(i+2, len(args))
				} else if strings.HasPrefix(arg, "-") {
					i++
				} else {
					break
				}
			}
			args = args[i:]
			continue
		}
		if base == "command" || base == "exec" || base == "nohup" {
			i := 1
			for i < len(args) {
				arg, literal := resolveShellWord(args[i])
				if !literal || !strings.HasPrefix(arg, "-") {
					break
				}
				if arg == "--" {
					i++
					break
				}
				if base == "command" && (arg == "-v" || arg == "-V") {
					return nil
				}
				if base == "exec" && (arg == "-a" || arg == "--argv0") {
					i += 2
					if i > len(args) {
						return nil
					}
				} else {
					i++
				}
			}
			args = args[i:]
			continue
		}
		return args
	}
	return args
}

func worktreeHomeFromAssignment(word *syntax.Word, home, cwd string) string {
	value, ok := worktreeWord(word, home)
	if !ok {
		return ""
	}
	_, value, _ = strings.Cut(value, "=")
	if value == "" {
		return ""
	}
	return worktreePath(value, cwd)
}

func worktreeWrapperDir(s *worktreeState, word *syntax.Word, prefix string) {
	value, ok := worktreeWord(word, s.home)
	if !ok {
		s.cwd = ""
		return
	}
	if prefix == "-D" {
		value = strings.TrimPrefix(value, "-D=")
	}
	s.cwd = worktreePath(strings.TrimPrefix(value, prefix), s.cwd)
}

func isShellAssignment(word string) bool {
	name, _, ok := strings.Cut(word, "=")
	if !ok || name == "" || !isShellNameStart(name[0]) {
		return false
	}
	for i := 1; i < len(name); i++ {
		if !isShellNameStart(name[i]) && (name[i] < '0' || name[i] > '9') {
			return false
		}
	}
	return true
}

func isShellNameStart(c byte) bool { return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// parseSimple parses text that is exactly one simple command and nothing else:
// no list, pipe, background job, coprocess, group or function.
func parseSimple(text string) (*syntax.Stmt, *syntax.CallExpr, bool) {
	if len(text) > MaxLiftBytes {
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

// LeadingCdCwd returns the directory selected by an exact leading `cd WORD &&`
// prefix at the head of a left-associative `&&` chain. The command text itself
// remains unchanged for all policy checks.
func LeadingCdCwd(text, cwd string) string {
	if len(text) > MaxLiftBytes {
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

// LiftsRefusal reports whether a regex match of re can be dismissed: the whole
// text is one simple command from a small allowlist of commands that never run
// their input, and re no longer matches after masking quoted-delimiter heredoc
// bodies and non-flag single-quoted argument interiors. Everything else keeps
// the regex refusal.
func LiftsRefusal(text string, re *regexp.Regexp) bool {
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
	start := 1
	if words[0] == "git" {
		start = 2
	} else if words[0] == "gh" || words[0] == "herdarchy" {
		start = 3
	}
	masked := []byte(text)
	for _, s := range spans {
		for i := s.a; i < s.b; i++ {
			masked[i] = ' '
		}
	}
	for _, w := range call.Args[start:] {
		sq, single := w.Parts[0].(*syntax.SglQuoted)
		if !single || len(w.Parts) != 1 {
			continue
		}
		s := span(w)
		if !isQuotedFlag(sq.Value) {
			for i := s.a + 1; i < s.b-1; i++ {
				masked[i] = ' '
			}
			continue
		}
		for i := s.a + 1; i < s.b-1; i++ {
			if masked[i] == ';' || masked[i] == '&' || masked[i] == '|' || masked[i] == '\n' {
				masked[i] = ' '
			}
		}
	}
	masked = ReLineContinuation.ReplaceAll(masked, nil)
	return !re.Match(masked)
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
		return len(w) > 1 && (w[1] == "commit" || (w[1] == "grep" && safeGitGrepArgs(w[2:])))
	case "gh":
		return len(w) > 2 && slices.Contains([]string{"pr", "issue", "release"}, w[1]) && slices.Contains([]string{"create", "edit", "comment"}, w[2])
	case "herdarchy":
		return len(w) > 2 && w[1] == "mail" && slices.Contains([]string{"send", "reply", "forward"}, w[2])
	}
	return false
}

func safeGitGrepArgs(args []string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, "--op") || strings.HasPrefix(a, "--textc") {
			return false
		}
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsRune(a, 'O') {
			return false
		}
	}
	return true
}

// CommitBoolShortFlags covers ASCII letters except git commit's value-taking
// short options (-C, -F, -S, -c, -m, -t, -u). Boolean flags such as -s and -o
// stay included so clusters like -sn and -on are still caught.
const CommitBoolShortFlags = "A-BD-EG-RT-Za-bd-ln-sv-z"

func isQuotedFlag(s string) bool {
	if len(s) < 2 || s[0] != '-' {
		return false
	}
	if s[1] == '-' {
		return len(s) >= 3 && ((s[2] >= 'a' && s[2] <= 'z') || (s[2] >= 'A' && s[2] <= 'Z'))
	}
	return (s[1] >= 'a' && s[1] <= 'z') || (s[1] >= 'A' && s[1] <= 'Z')
}

var reCommitShortNWord = regexp.MustCompile(`^-[` + CommitBoolShortFlags + `]*n`)

// ReLineContinuation matches shell line continuations.
var ReLineContinuation = regexp.MustCompile(`\\(?:\r\n|\r|\n)`)

// HasGitHookSkipAST walks parsed CallExprs on raw cmd text (unwrapping env and
// command) to catch quoted, spliced, escaped, or ANSI-C encoded git hook-skip
// flags and global -c/--config-env hook overrides that regex rules can miss.
func HasGitHookSkipAST(cmd string) bool {
	if len(cmd) > MaxLiftBytes || !strings.Contains(cmd, "git") {
		return false
	}
	f, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err != nil {
		return false
	}
	found := false
	syntax.Walk(f, func(node syntax.Node) bool {
		if found {
			return false
		}
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		idx := unwrapGitIndex(call.Args)
		if idx < 0 || idx+1 >= len(call.Args) {
			return true
		}
		i := idx + 1
		for i < len(call.Args) {
			w, ok := resolveShellWord(call.Args[i])
			if !ok {
				w = leadingShellLiteral(call.Args[i])
				if hasHookConfigFlag(w) {
					found = true
					return false
				}
				if strings.HasPrefix(w, "-") {
					i++
					continue
				}
				return true
			}
			switch {
			case w == "-c" || w == "--config-env":
				if i+1 < len(call.Args) {
					kv, ok := resolveShellWord(call.Args[i+1])
					if !ok {
						kv = leadingShellLiteral(call.Args[i+1])
					}
					if isHookConfigKV(kv) {
						found = true
						return false
					}
				}
				i += 2
			case hasHookConfigFlag(w):
				found = true
				return false
			case w == "-C" || w == "--git-dir" || w == "--work-tree" || w == "--namespace":
				i += 2
			case strings.HasPrefix(w, "-"):
				i++
			default:
				goto subcmd
			}
		}
	subcmd:
		if i >= len(call.Args) {
			return true
		}
		sub, ok := resolveShellWord(call.Args[i])
		if !ok || (sub != "commit" && sub != "push") {
			return true
		}
		for j := i + 1; j < len(call.Args); j++ {
			w, ok := resolveShellWord(call.Args[j])
			if !ok {
				w = leadingShellLiteral(call.Args[j])
				if (sub == "commit" && reCommitShortNWord.MatchString(w)) || isNoVerifyPrefix(w) {
					found = true
					return false
				}
				continue
			}
			if w == "--" {
				break
			}
			if sub == "commit" && slices.Contains(commitValueFlags, w) {
				j++
				continue
			}
			if (sub == "commit" && reCommitShortNWord.MatchString(w)) || isNoVerifyPrefix(w) {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func isNoVerifyPrefix(w string) bool {
	base, _, _ := strings.Cut(w, "=")
	return strings.HasPrefix(base, "--no-v") && strings.HasPrefix("--no-verify", base)
}

func hasHookConfigFlag(w string) bool {
	if kv, ok := strings.CutPrefix(w, "--config-env="); ok {
		return isHookConfigKV(kv)
	}
	return strings.HasPrefix(w, "-c") && isHookConfigKV(w[2:])
}

func leadingShellLiteral(w *syntax.Word) string {
	var b strings.Builder
	var walk func([]syntax.WordPart, bool) bool
	walk = func(parts []syntax.WordPart, dq bool) bool {
		for _, p := range parts {
			if d, ok := p.(*syntax.DblQuoted); ok {
				if !walk(d.Parts, true) {
					return false
				}
				continue
			}
			if _, ok := p.(*syntax.Lit); ok && dq {
				p = &syntax.DblQuoted{Parts: []syntax.WordPart{p}}
			} else if _, ok := p.(*syntax.Lit); !ok {
				if _, ok := p.(*syntax.SglQuoted); !ok {
					return false
				}
			}
			s, err := expand.Literal(&expand.Config{Env: expand.ListEnviron()}, &syntax.Word{Parts: []syntax.WordPart{p}})
			if err != nil {
				return false
			}
			b.WriteString(s)
		}
		return true
	}
	walk(w.Parts, false)
	return b.String()
}

var commitValueFlags = []string{"-m", "-F", "-C", "-c", "-t", "--message", "--file", "--reuse-message", "--reedit-message", "--template", "--author", "--date", "--cleanup", "--fixup", "--squash", "--trailer"}

func unwrapGitIndex(args []*syntax.Word) int {
	for idx := 0; idx < len(args); {
		w, ok := resolveShellWord(args[idx])
		if !ok {
			return -1
		}
		base := filepath.Base(w)
		if base == "git" {
			return idx
		}
		if base != "env" && base != "command" {
			return -1
		}
		for idx++; idx < len(args); {
			aw, ok := resolveShellWord(args[idx])
			if !ok {
				if base == "env" && strings.Contains(leadingShellLiteral(args[idx]), "=") {
					idx++
					continue
				}
				break
			}
			if aw == "--" {
				idx++
				break
			}
			if base == "command" && (aw == "-v" || aw == "-V") {
				return -1
			}
			if base == "env" && (aw == "-u" || aw == "-C" || aw == "--unset" || aw == "--chdir") {
				idx += 2
				continue
			}
			if strings.HasPrefix(aw, "-") || (base == "env" && strings.Contains(aw, "=")) {
				idx++
				continue
			}
			break
		}
	}
	return -1
}

func isHookConfigKV(kv string) bool {
	lower := strings.ToLower(kv)
	return strings.HasPrefix(lower, "core.hookspath") || strings.HasPrefix(lower, "hook.")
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

// MatchHeadArg reads --match-head-commit from the top-level argument words of
// a single simple command; the last occurrence wins, as in gh. ok is false when
// the text is anything else, and the caller keeps the regex extraction.
func MatchHeadArg(cmd string) (sha string, ok bool) {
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
