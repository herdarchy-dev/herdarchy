package gate

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// MaxLiftBytes bounds the text the parser looks at; longer text keeps the
// regex result unchanged.
const MaxLiftBytes = 16 << 10

type textSpan struct{ a, b int }

const maxShellCommandDepth = 24

const foregroundSleepWaitLimit = 60 * time.Second

var reSleepDuration = regexp.MustCompile(`^([0-9]+(?:\.[0-9]*)?|\.[0-9]+)([smhd]?)$`)

func RefusesHerdrPaneRunAgent(text string) bool { return shellTextHasAgent(text, 0, false) }

func RefusesGitWorktreeRemove(text, home string) bool {
	file, err := syntax.NewParser().Parse(strings.NewReader(text), "")
	if err != nil {
		return strings.Contains(text, "git") && strings.Contains(text, "worktree") && strings.Contains(text, "remove")
	}
	safeCall := topLevelWorktreeCall(file)
	refused := false
	syntax.Walk(file, func(n syntax.Node) bool {
		call, ok := n.(*syntax.CallExpr)
		if !ok {
			return !refused
		}
		candidate, allowed := worktreeCall(call, home)
		if candidate && (call != safeCall || !allowed) {
			refused = true
		}
		return !refused
	})
	return refused
}

// MaskSSHRemoteCommandArgs hides literal ssh arguments from local path checks.
// Dynamic words remain visible so checks stay conservative when they cannot
// determine what the local shell will expand.
func MaskSSHRemoteCommandArgs(text string) string {
	if len(text) > MaxLiftBytes {
		return text
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(text), "")
	if err != nil {
		return text
	}
	masked := []byte(text)
	syntax.Walk(file, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		name, ok := resolveShellWord(call.Args[0])
		if !ok || filepath.Base(name) != "ssh" {
			return true
		}
		for _, arg := range call.Args[1:] {
			if _, ok := resolveShellWord(arg); !ok {
				continue
			}
			start, end := int(arg.Pos().Offset()), int(arg.End().Offset())
			if start < 0 || end > len(masked) {
				continue
			}
			for i := start; i < end; i++ {
				if masked[i] != '\n' && masked[i] != '\r' {
					masked[i] = ' '
				}
			}
		}
		return true
	})
	return string(masked)
}

func topLevelWorktreeCall(file *syntax.File) *syntax.CallExpr {
	if len(file.Stmts) != 1 || !plainWorktreeStmt(file.Stmts[0]) {
		return nil
	}
	stmt := file.Stmts[0]
	if call, ok := stmt.Cmd.(*syntax.CallExpr); ok {
		return call
	}
	chain, ok := stmt.Cmd.(*syntax.BinaryCmd)
	if !ok || chain.Op != syntax.AndStmt || !plainCDStmt(chain.X) || !plainWorktreeStmt(chain.Y) {
		return nil
	}
	call, ok := chain.Y.Cmd.(*syntax.CallExpr)
	if !ok {
		return nil
	}
	return call
}

func plainWorktreeStmt(stmt *syntax.Stmt) bool {
	return stmt != nil && !stmt.Negated && !stmt.Background && !stmt.Coprocess && len(stmt.Redirs) == 0
}

func worktreeCall(call *syntax.CallExpr, home string) (bool, bool) {
	if len(call.Args) == 0 {
		return false, false
	}
	safe, args := !hasHomeAssignment(call.Assigns), call.Args
	for len(args) > 0 {
		name, ok := worktreeWord(args[0], home)
		if !ok {
			return hasWorktreeRemove(args, home), false
		}
		switch filepath.Base(name) {
		case "git":
			return gitWorktreeRemove(args[1:], home, safe)
		case "env":
			i := 1
			for i < len(args) {
				value, literal := worktreeWord(args[i], home)
				if literal && isShellAssignment(value) {
					safe = safe && assignmentName(value) != "HOME"
					i++
					continue
				}
				if literal && value == "--" {
					i++
					break
				}
				if !literal || strings.HasPrefix(value, "-") {
					return hasWorktreeRemove(args[i:], home), false
				}
				break
			}
			args = args[i:]
		case "command", "exec", "sudo":
			i := 1
			for i < len(args) {
				value, literal := worktreeWord(args[i], home)
				if filepath.Base(name) == "sudo" && literal && isShellAssignment(value) {
					safe = safe && assignmentName(value) != "HOME"
					i++
					continue
				}
				if literal && value == "--" {
					i++
					break
				}
				if !literal || strings.HasPrefix(value, "-") {
					return hasWorktreeRemove(args[i+1:], home), false
				}
				break
			}
			if i == len(args) {
				return false, false
			}
			args = args[i:]
		default:
			return false, false
		}
	}
	return false, false
}

func gitWorktreeRemove(args []*syntax.Word, home string, safe bool) (bool, bool) {
	i := 0
	for i < len(args) {
		arg, ok := worktreeWord(args[i], home)
		if !ok {
			return hasWorktreeRemove(args[i+1:], home), false
		}
		if arg == "worktree" {
			break
		}
		switch {
		case arg == "-C" && i+1 < len(args):
			if _, literal := worktreeWord(args[i+1], home); !literal {
				return hasWorktreeRemove(args[i+1:], home), false
			}
			i += 2
		case arg == "--no-pager":
			i++
		case strings.HasPrefix(arg, "-"):
			return hasWorktreeRemove(args[i+1:], home), false
		default:
			return false, false
		}
	}
	if i+1 >= len(args) {
		return false, false
	}
	verb, ok := worktreeWord(args[i+1], home)
	if !ok {
		return true, false
	}
	if verb != "remove" {
		return false, false
	}
	i += 2
	for i < len(args) {
		arg, ok := worktreeWord(args[i], home)
		if !ok {
			return true, false
		}
		if arg == "--" {
			i++
			break
		}
		if arg == "-f" || arg == "--force" {
			i++
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return true, false
		}
		break
	}
	if i == len(args) {
		return true, false
	}
	target, ok := worktreeWord(args[i], home)
	if !ok {
		return true, false
	}
	if i != len(args)-1 || !filepath.IsAbs(target) {
		return true, false
	}
	if _, err := os.Stat(target); err != nil {
		return true, false
	}
	return true, safe && !managedWorktreePath(target, home)
}

func hasHomeAssignment(assigns []*syntax.Assign) bool {
	for _, assign := range assigns {
		if assign.Name != nil && assign.Name.Value == "HOME" {
			return true
		}
	}
	return false
}

func assignmentName(value string) string {
	name, _, _ := strings.Cut(value, "=")
	return name
}

func hasWorktreeRemove(args []*syntax.Word, home string) bool {
	hasWorktree, hasRemove := false, false
	for _, arg := range args {
		value, ok := worktreeWord(arg, home)
		if !ok {
			value = leadingShellLiteral(arg)
		}
		hasWorktree = hasWorktree || strings.Contains(value, "worktree")
		hasRemove = hasRemove || strings.Contains(value, "remove")
		if hasWorktree && hasRemove {
			return true
		}
	}
	return false
}

func worktreeWord(word *syntax.Word, home string) (string, bool) {
	if word == nil {
		return "", false
	}
	value, err := expand.Literal(&expand.Config{Env: expand.ListEnviron("HOME=" + home), NoUnset: true}, word)
	if err != nil || strings.ContainsAny(value, "*?[]{}") || home == "" && strings.HasPrefix(value, "~") {
		return "", false
	}
	return value, true
}

func managedWorktreePath(path, home string) bool {
	if !filepath.IsAbs(path) {
		return true
	}
	path = filepath.Clean(path)
	roots := []string{"/.herdr/worktrees"}
	if filepath.IsAbs(home) {
		roots = append(roots, filepath.Join(home, ".herdr", "worktrees"))
	}
	for _, root := range roots {
		if pathWithin(path, root) || sameFilesystemPathWithin(path, root) {
			return true
		}
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return true
	}
	for _, root := range roots {
		resolvedRoot, err := filepath.EvalSymlinks(root)
		if err == nil {
			if pathWithin(resolved, resolvedRoot) || sameFilesystemPathWithin(resolved, resolvedRoot) {
				return true
			}
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}

func pathWithin(path, root string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func sameFilesystemPathWithin(path, root string) bool {
	rootInfo, err := os.Stat(root)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	for current := filepath.Clean(path); ; current = filepath.Dir(current) {
		info, err := os.Stat(current)
		if err != nil {
			return true
		}
		if os.SameFile(info, rootInfo) {
			return true
		}
		parent := filepath.Dir(current)
		if parent == current {
			return false
		}
	}
}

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
	args = unwrapShellWrappers(args)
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
	args = unwrapShellWrappers(args)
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
	if payload := shellCommandPayload(args); payload != "" {
		return shellTextHasAgent(payload, depth+1, true)
	}
	return false
}

func unwrapShellWrappers(args []*syntax.Word) []*syntax.Word {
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
					i++
					continue
				}
				if !literal {
					break
				}
				if arg == "--" {
					i++
					options = false
				} else if isShellAssignment(arg) {
					i++
				} else if options && strings.HasPrefix(arg, "-") {
					if arg == "-u" || arg == "--unset" || arg == "-C" || arg == "--chdir" || arg == "-S" || arg == "--split-string" {
						i += 2
						if i > len(args) {
							return nil
						}
					} else {
						i++
					}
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

// RefusesLongForegroundSleep reports whether foreground sleep commands total a minute.
func RefusesLongForegroundSleep(text string, runInBackground bool) bool {
	return !runInBackground && foregroundSleepDuration(text, 0) >= foregroundSleepWaitLimit
}

func foregroundSleepDuration(text string, depth int) time.Duration {
	if depth > maxShellCommandDepth {
		return foregroundSleepWaitLimit
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(text), "")
	if err != nil {
		return 0
	}
	var total time.Duration
	addWait := func(wait time.Duration) { total = min(total+wait, foregroundSleepWaitLimit) }
	syntax.Walk(file, func(node syntax.Node) bool {
		if stmt, ok := node.(*syntax.Stmt); ok && (stmt.Background || stmt.Coprocess) {
			return false
		}
		call, ok := node.(*syntax.CallExpr)
		if !ok {
			return true
		}
		args := unwrapShellWrappers(call.Args)
		if len(args) == 0 {
			return true
		}
		name, ok := resolveShellWord(args[0])
		if !ok {
			return true
		}
		if filepath.Base(name) == "sleep" {
			for _, arg := range args[1:] {
				value, literal := resolveShellWord(arg)
				if !literal {
					continue
				}
				wait, valid := parseSleepDuration(value)
				if !valid {
					continue
				}
				addWait(wait)
			}
		} else if payload := shellCommandPayload(args); payload != "" {
			addWait(foregroundSleepDuration(payload, depth+1))
		}
		return total < foregroundSleepWaitLimit
	})
	return total
}

// leadGitWrites are the git subcommands that create or publish commits.
var leadGitWrites = []string{"commit", "push", "cherry-pick", "revert", "am"}

// RefusesLeadGitWrite returns the first git write subcommand that text runs directly,
// through env or command style wrappers, or in a literal sh -c payload.
func RefusesLeadGitWrite(text string) (string, bool) {
	sub := leadGitWrite(text, 0)
	return sub, sub != ""
}

func RefusesHerdarchyXDG(text string) bool {
	return strings.Contains(text, "XDG_") && strings.Contains(text, "herdarchy") && herdarchyXDG(text, false, 0)
}

func herdarchyXDG(text string, inherited bool, depth int) bool {
	file, err := syntax.NewParser().Parse(strings.NewReader(text), "")
	if err != nil || depth > maxShellCommandDepth {
		return true
	}
	overrides := func(name string) bool { return name == "XDG_CONFIG_HOME" || name == "XDG_STATE_HOME" }
	found := false
	syntax.Walk(file, func(node syntax.Node) bool {
		switch call := node.(type) {
		case *syntax.DeclClause:
			for _, assign := range call.Args {
				inherited = inherited || assign.Name != nil && overrides(assign.Name.Value)
			}
		case *syntax.CallExpr:
			changed := inherited
			for _, assign := range call.Assigns {
				changed = changed || assign.Name != nil && overrides(assign.Name.Value)
			}
			if len(call.Args) == 0 {
				inherited = changed
				return true
			}
			args := unwrapShellWrappers(call.Args)
			if len(args) == 0 {
				return true
			}
			for _, word := range call.Args[:len(call.Args)-len(args)] {
				changed = changed || overrides(assignmentName(leadingShellLiteral(word)))
			}
			name, _ := resolveShellWord(args[0])
			if changed && filepath.Base(name) == "herdarchy" {
				found = true
			} else if payload := shellCommandPayload(args); payload != "" {
				found = found || herdarchyXDG(payload, changed, depth+1)
			}
		}
		return !found
	})
	return found
}

func leadGitWrite(text string, depth int) string {
	if depth > maxShellCommandDepth {
		return "commit/push" // too deeply nested to inspect: refuse
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(text), "")
	if err != nil {
		return ""
	}
	found := ""
	syntax.Walk(file, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok || found != "" {
			return found == ""
		}
		args := unwrapShellWrappers(call.Args)
		if len(args) == 0 {
			return true
		}
		if name, ok := resolveShellWord(args[0]); ok && filepath.Base(name) == "git" {
			if sub := gitSubcommand(args[1:]); slices.Contains(leadGitWrites, sub) {
				found = sub
			}
		} else if payload := shellCommandPayload(args); payload != "" {
			found = leadGitWrite(payload, depth+1)
		}
		return found == ""
	})
	return found
}

// gitSubcommand skips git's global options, whose values may be dynamic, and
// returns the subcommand, or "" when it is missing or not a literal.
func gitSubcommand(args []*syntax.Word) string {
	for i := 0; i < len(args); i++ {
		word, ok := resolveShellWord(args[i])
		if !ok {
			word = leadingShellLiteral(args[i])
		}
		switch {
		case ok && slices.Contains([]string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env", "--attr-source"}, word):
			i++
		case strings.HasPrefix(word, "-"):
		case ok:
			return word
		default:
			return ""
		}
	}
	return ""
}

func parseSleepDuration(value string) (time.Duration, bool) {
	parts := reSleepDuration.FindStringSubmatch(value)
	if parts == nil {
		return 0, false
	}
	unit := time.Second
	switch parts[2] {
	case "m":
		unit = time.Minute
	case "h":
		unit = time.Hour
	case "d":
		unit = 24 * time.Hour
	}
	n, err := strconv.ParseFloat(parts[1], 64)
	if err != nil || n >= float64(foregroundSleepWaitLimit)/float64(unit) {
		return foregroundSleepWaitLimit, true
	}
	return time.Duration(n * float64(unit)), true
}

func shellCommandPayload(args []*syntax.Word) string {
	name, ok := resolveShellWord(args[0])
	if !ok || !slices.Contains([]string{"sh", "bash", "zsh"}, filepath.Base(name)) {
		return ""
	}
	for i := 1; i+1 < len(args); i++ {
		flag, literal := resolveShellWord(args[i])
		if !literal || flag == "--" || !strings.HasPrefix(flag, "-") {
			break
		}
		if !strings.HasPrefix(flag, "--") && strings.Contains(flag[1:], "c") {
			payload, _ := resolveShellWord(args[i+1])
			return payload
		}
	}
	return ""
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
	dir, ok := plainWord(call.Args[1])
	return ok && dir != "-"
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
