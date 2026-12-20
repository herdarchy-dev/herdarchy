package cli

// hooksRevision is the plugin hooks files' revision, which every hook passes
// in hooksRevEnv. Any change to a hooks file bumps it.
const hooksRevision = 1

// hooksRevEnv is an environment prefix, which an older binary ignores.
const hooksRevEnv = "HERDARCHY_HOOKS_REV"

const staleHooksNotice = "Herdarchy: this session's hooks are older than the installed herdarchy; restart or resume the session.\n"
