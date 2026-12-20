package cli

import (
	"strconv"
	"strings"
)

// hooksRevision is the revision of the plugin hooks files, which every hook
// command passes in hooksRevEnv. Any change to a hooks file bumps it. Agents
// read hooks files only at session start, so a hook passes its session's.
const hooksRevision = 1

// hooksRevEnv is set by the shell command line of every plugin hook. An old
// binary ignores it, so a newer hooks file never breaks an older binary.
const hooksRevEnv = "HERDARCHY_HOOKS_REV"

const staleHooksNotice = "Herdarchy: this session's hooks are older than the installed herdarchy; restart or resume the session.\n"

// hooksRevOf returns the hooks revision the hook passed, or 0 for none.
func hooksRevOf(env Env) int {
	n, err := strconv.Atoi(strings.TrimSpace(env.Getenv(hooksRevEnv)))
	if err != nil {
		return 0
	}
	return n
}
