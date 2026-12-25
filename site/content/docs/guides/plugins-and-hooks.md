---
title: Plugins and Hooks
description: The hook plugin for each agent CLI, the Herdr lifecycle plugin, and what every hook does.
weight: 10
prev: docs/getting-started
next: docs/guides/mail
---

Herdarchy runs no daemon. Agent hooks and Herdr events call the `herdarchy` CLI at the right moments, and four small plugins register them.

| Plugin      | Directory                                                                                          | Registers                                              |
| ----------- | -------------------------------------------------------------------------------------------------- | ------------------------------------------------------ |
| Claude Code | [`plugins/claude/`](https://github.com/herdarchy-dev/herdarchy/tree/main/plugins/claude)           | Mail hooks, the mail waiter, and the command gate      |
| Codex       | [`plugins/codex/`](https://github.com/herdarchy-dev/herdarchy/tree/main/plugins/codex)             | Mail hooks and the command gate                        |
| Antigravity | [`plugins/antigravity/`](https://github.com/herdarchy-dev/herdarchy/tree/main/plugins/antigravity) | Mail hooks and the command gate                        |
| Herdr       | [`plugins/herdr/`](https://github.com/herdarchy-dev/herdarchy/tree/main/plugins/herdr)             | Tab labels, blocked-agent notices, and workspace order |

[Getting Started](/docs/getting-started/#install-the-plugins) has the install commands. The [agent skill](https://github.com/herdarchy-dev/herdarchy/blob/main/skills/herdarchy/SKILL.md) is separate from the plugins; it teaches an agent when to use which command.

## Agent hooks

| Moment                        | Claude Code        | Codex              | Antigravity     | Command                                                                        |
| ----------------------------- | ------------------ | ------------------ | --------------- | ------------------------------------------------------------------------------ |
| Session starts                | `SessionStart`     | `SessionStart`     | `SessionStart`  | [`mail hook start`](/docs/reference/internal/mail-hook/start/)                 |
| Turn starts                   | `UserPromptSubmit` | `UserPromptSubmit` | `PreInvocation` | [`mail hook prompt`](/docs/reference/internal/mail-hook/prompt/)               |
| Turn ends                     | `Stop`             | `Stop`             | `Stop`          | [`mail hook stop`](/docs/reference/internal/mail-hook/stop/)                   |
| User interrupts               | `Interrupt`        | `Interrupt`        | through `Stop`  | [`mail hook interrupt`](/docs/reference/internal/mail-hook/interrupt/)         |
| API error ends the turn       | `StopFailure`      | none               | through `Stop`  | [`mail hook stopfailure`](/docs/reference/internal/mail-hook/stopfailure/)     |
| Model request fails           | none               | `PostModelRequest` | none            | [`mail hook model-request`](/docs/reference/internal/mail-hook/model-request/) |
| Shell command is about to run | `PreToolUse`       | `PreToolUse`       | `PreToolUse`    | [`gate bash`](/docs/reference/cli/gate/bash/)                                  |

An idle Claude Code session is woken for mail by [`mail hook wait`](/docs/reference/internal/mail-hook/wait/), which runs in the background. Codex and Antigravity have no such hook, so `mail send` and `mail sweep` type a short nudge into their pane, and only when its input box is empty. The [Mail guide](/docs/guides/mail/#the-hooks) explains how each host wakes; [Mail Internals](/docs/architecture/mail-internals/) covers turns, verdicts and faults.

The mail hooks do nothing in a pane that has no agent name or on a machine with no `[deployment]` table.

## Herdr plugin

The Herdr plugin forwards lifecycle events to the CLI:

| Herdr event                                                  | Command                                                      | Effect                                           |
| ------------------------------------------------------------ | ------------------------------------------------------------ | ------------------------------------------------ |
| `pane.agent_status_changed`                                  | [`role tab-title`](/docs/reference/internal/role-tab-title/) | Updates the tab label and reports blocked agents |
| `workspace.created`, `workspace.renamed`, `workspace.closed` | [`workspace sort`](/docs/reference/cli/workspace/sort/)      | Sorts the local sidebar                          |

It looks for `herdarchy` on `PATH`, then in `~/.local/bin`, and does nothing when neither has it. To run the plugin from a local clone, use `herdr plugin link ./plugins/herdr`.

### Tab labels

The agent hooks and the Herdr plugin keep each agent's tab label in the form `prefix status title`, for example `🤖 🚧 lead-example: Fix the login bug`.

| Prefix | Tab                                                                                                                    |
| ------ | ---------------------------------------------------------------------------------------------------------------------- |
| 🤖     | Meta or a Lead                                                                                                         |
| 💬     | A consultation pane, marked `herdarchy-consult=1` by [`tab consult`](/docs/reference/cli/tab/consult/). It replaces 🤖 |
| none   | A Worker or any other agent                                                                                            |

| Status | Meaning                                                                                                                                |
| ------ | -------------------------------------------------------------------------------------------------------------------------------------- |
| 🚧     | Working on a turn                                                                                                                      |
| ✋     | Blocked: waiting for approval or input. A fixed notice replaces the title. Older labels use ⛔, which is still recognized              |
| ✅     | The turn ended                                                                                                                         |
| 💤     | Idle                                                                                                                                   |
| 🚨     | An API error ended the turn, such as a 429 or 403 response. A successful model request retry clears it and restores the working status |
| 🏁     | Finished: the role was collected with `worker collect --keep-open`, or its record is closed                                            |

The title of a tracked role is its name and the first line of its ask. Titles are cut at 32 characters. Other tabs use the first of these that is useful:

1. the terminal title;
2. the last title that the tab had;
3. the first line of the prompt;
4. the name of the working directory.

A terminal title that looks like a path, a shell prompt or a command line is skipped. That covers text that starts with `env`, `cd` or `KEY=VALUE`, and text with flags (`-x`, `--name`) or shell operators (`&&`, `||`, `;`, `|`).

A tab that you rename yourself keeps your label. Herdarchy replaces only the label it set last. Before it has set one, it replaces only default names, the role's own name, and labels that already carry a status emoji.

## Worker names follow the model

A Worker's name carries its engine, as in `worker-claude-fix-login`. When a Worker switches to a model that `[naming.engines]` maps to another engine, Herdarchy renames the role in herdr and in the store at the next hook or mail sweep. It leaves the name alone when the new name is taken or the role has an open handoff.

## Check that hooks run

```sh
herdarchy status --enforcers
```

This lists recent hook and gate events, and whether Codex still trusts the installed hooks. Codex asks you to approve the hooks again after they change. A session that was running at that time keeps its old approval, so restart it. Patrol reports these cases as `enforcer_down` and `hook_trust_stale`.
