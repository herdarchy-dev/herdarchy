---
title: Plugins and Hooks
description: The hook plugin for each agent CLI, the Herdr lifecycle plugin, and what every hook does.
weight: 10
prev: docs/guides
next: docs/guides/mail
---

Herdarchy runs no background daemon. Instead, four lightweight plugins wire agent CLI hooks and Herdr lifecycle events directly to the `herdarchy` CLI at the moments when mail, gates, or UI state need attention. See [Getting Started](/docs/getting-started/#install-the-plugins) for installation commands, and note that the separate [agent skill](https://github.com/herdarchy-dev/herdarchy/blob/main/skills/herdarchy/SKILL.md) teaches agents when to run each command.

The table below lists each plugin, its repository directory, and the integrations it registers:

| Plugin      | Directory                                                                                          | Registers                                              |
| ----------- | -------------------------------------------------------------------------------------------------- | ------------------------------------------------------ |
| Claude Code | [`plugins/claude/`](https://github.com/herdarchy-dev/herdarchy/tree/main/plugins/claude)           | Mail hooks, the mail waiter, and the command gate      |
| Codex       | [`plugins/codex/`](https://github.com/herdarchy-dev/herdarchy/tree/main/plugins/codex)             | Mail hooks and the command gate                        |
| Antigravity | [`plugins/antigravity/`](https://github.com/herdarchy-dev/herdarchy/tree/main/plugins/antigravity) | Mail hooks and the command gate                        |
| Herdr       | [`plugins/herdr/`](https://github.com/herdarchy-dev/herdarchy/tree/main/plugins/herdr)             | Tab labels, blocked-agent notices, and workspace order |

## Agent hooks

Each agent plugin binds native CLI lifecycle events to Herdarchy's mail hooks and shell command gate. The mail hooks exit without doing anything in panes that have no registered agent name or on machines without a `[deployment]` configuration table:

| Moment                        | Claude Code        | Codex              | Antigravity     | Command                                                                        |
| ----------------------------- | ------------------ | ------------------ | --------------- | ------------------------------------------------------------------------------ |
| Session starts                | `SessionStart`     | `SessionStart`     | `SessionStart`  | [`mail hook start`](/docs/reference/internal/mail-hook/start/)                 |
| Turn starts                   | `UserPromptSubmit` | `UserPromptSubmit` | `PreInvocation` | [`mail hook prompt`](/docs/reference/internal/mail-hook/prompt/)               |
| Turn ends                     | `Stop`             | `Stop`             | `Stop`          | [`mail hook stop`](/docs/reference/internal/mail-hook/stop/)                   |
| User interrupts               | `Interrupt`        | `Interrupt`        | through `Stop`  | [`mail hook interrupt`](/docs/reference/internal/mail-hook/interrupt/)         |
| API error ends the turn       | `StopFailure`      | none               | through `Stop`  | [`mail hook stopfailure`](/docs/reference/internal/mail-hook/stopfailure/)     |
| Model request fails           | none               | `PostModelRequest` | none            | [`mail hook model-request`](/docs/reference/internal/mail-hook/model-request/) |
| Shell command is about to run | `PreToolUse`       | `PreToolUse`       | `PreToolUse`    | [`gate bash`](/docs/reference/cli/gate/bash/)                                  |

How an idle session wakes for incoming mail depends on the agent CLI. Claude Code runs [`mail hook wait`](/docs/reference/internal/mail-hook/wait/) in the background so idle sessions wake automatically when new mail arrives. Codex and Antigravity have no equivalent wait hook, so `mail send` and `mail sweep` type a short nudge into their pane only when its input box is empty. See the [Mail guide](/docs/guides/mail/#the-hooks) for host wake behavior and [Mail Internals](/docs/architecture/mail-internals/) for turns, verdicts, and faults.

## Herdr plugin

The Herdr plugin subscribes to terminal lifecycle events and invokes `herdarchy` to keep tab labels accurate and the workspace sidebar sorted:

| Herdr event                                                  | Command                                                      | Effect                                           |
| ------------------------------------------------------------ | ------------------------------------------------------------ | ------------------------------------------------ |
| `pane.agent_status_changed`                                  | [`role tab-title`](/docs/reference/internal/role-tab-title/) | Updates the tab label and reports blocked agents |
| `workspace.created`, `workspace.renamed`, `workspace.closed` | [`workspace sort`](/docs/reference/cli/workspace/sort/)      | Sorts the local sidebar                          |

When a Herdr event fires, the plugin searches for `herdarchy` on `PATH` and then in `~/.local/bin`, doing nothing if neither location has the binary. To load the plugin from a local repository clone during development, run `herdr plugin link ./plugins/herdr`.

### Tab labels

Agent hooks and the Herdr plugin format each managed tab label as `prefix status title`—for example, `🤖 🚧 lead-example: Fix the login bug`. The prefix identifies whether the pane holds a top-level role, a consultation session, or a Worker:

| Prefix | Tab                                                                                                                    |
| ------ | ---------------------------------------------------------------------------------------------------------------------- |
| 🤖     | Meta or a Lead                                                                                                         |
| 💬     | A consultation pane, marked `herdarchy-consult=1` by [`tab consult`](/docs/reference/cli/tab/consult/). It replaces 🤖 |
| none   | A Worker or any other agent                                                                                            |

The status emoji reflects the agent's current turn or lifecycle state:

| Status | Meaning                                                                                                                                |
| ------ | -------------------------------------------------------------------------------------------------------------------------------------- |
| 🚧     | Working on a turn                                                                                                                      |
| ✋     | Blocked: waiting for approval or input. A fixed notice replaces the title. Older labels use ⛔, which is still recognized              |
| ✅     | The turn ended                                                                                                                         |
| 💤     | Idle                                                                                                                                   |
| 🚨     | An API error ended the turn, such as a 429 or 403 response. A successful model request retry clears it and restores the working status |
| 🏁     | Finished: the role was collected with `worker collect --keep-open`, or its record is closed                                            |

Herdarchy derives the title segment from the role record or terminal metadata and truncates every title at 32 characters. Meta and Leads use their role names; Workers use their name followed by the first line of the open ask. For untracked tabs, Herdarchy uses the first useful value from this fallback order:

1. the terminal title;
2. the last title that the tab had;
3. the first line of the prompt;
4. the name of the working directory.

To prevent noisy tab bars, Herdarchy skips terminal titles that look like file paths, shell prompts, or raw command lines. Specifically, a terminal title is ignored when it starts with `env`, `cd`, or `KEY=VALUE`, or when it contains flags (`-x`, `--name`) or shell operators (`&&`, `||`, `;`, `|`).

Manual tab renames are preserved so Herdarchy never overwrites labels you choose yourself. Once Herdarchy has set a tab's label, it only updates that label if the current text still matches what Herdarchy last wrote. Before setting a label for the first time, Herdarchy replaces only default names, the role's own name, or labels that already carry a status emoji.

## Worker names follow the model

A Worker's name embeds its engine, such as `worker-claude-fix-login`. If a Worker switches to a model that `[naming.engines]` maps to a different engine, Herdarchy renames the role in both herdr and the local store during the next hook or mail sweep. Herdarchy leaves the existing name unchanged if the target name is already taken or if the role has an open handoff.

## Check that hooks run

Verify that hooks and gates are firing properly by running the enforcer status check:

```sh
herdarchy status --enforcers
```

The output lists recent hook and gate events and reports whether Codex still trusts your installed plugin hooks. Whenever Codex hooks change, Codex prompts you to approve them again; any Codex session that was already running retains its previous approval and must be restarted. Patrol reports missing liveness or outdated trust as `enforcer_down` and `hook_trust_stale`.
