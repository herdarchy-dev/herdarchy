---
title: Plugins and Hooks
description: The hook plugin for each agent CLI, the Herdr lifecycle plugin, and what every hook does.
weight: 10
---

Herdarchy runs no daemon. Agent hooks and Herdr events call the `herdarchy` CLI at the right moments, and four small plugins register them.

| Plugin | Directory | Registers |
| --- | --- | --- |
| Claude Code | [`plugins/claude/`](https://github.com/herdarchy-dev/herdarchy/tree/main/plugins/claude) | Mail hooks, the mail waiter, and the command gate |
| Codex | [`plugins/codex/`](https://github.com/herdarchy-dev/herdarchy/tree/main/plugins/codex) | Mail hooks and the command gate |
| Antigravity | [`plugins/antigravity/`](https://github.com/herdarchy-dev/herdarchy/tree/main/plugins/antigravity) | Mail hooks and the command gate |
| Herdr | [`plugins/herdr/`](https://github.com/herdarchy-dev/herdarchy/tree/main/plugins/herdr) | Tab labels, blocked-agent notices, and workspace order |

[Getting Started](/docs/getting-started/#install-the-plugins) has the install commands. The [agent skill](https://github.com/herdarchy-dev/herdarchy/blob/main/skills/herdarchy/SKILL.md) is separate from the plugins; it teaches an agent when to use which command.

## Agent hooks

| Moment | Claude Code | Codex | Antigravity | Command |
| --- | --- | --- | --- | --- |
| Session starts | `SessionStart` | `SessionStart` | `SessionStart` | [`mail hook start`](/docs/reference/internal/mail-hook/start/) |
| Turn starts | `UserPromptSubmit` | `UserPromptSubmit` | `PreInvocation` | [`mail hook prompt`](/docs/reference/internal/mail-hook/prompt/) |
| Turn ends | `Stop` | `Stop` | `Stop` | [`mail hook stop`](/docs/reference/internal/mail-hook/stop/) |
| User interrupts | `Interrupt` | `Interrupt` | through `Stop` | [`mail hook interrupt`](/docs/reference/internal/mail-hook/interrupt/) |
| API error ends the turn | `StopFailure` | none | through `Stop` | [`mail hook stopfailure`](/docs/reference/internal/mail-hook/stopfailure/) |
| Model request fails | none | `PostModelRequest` | none | [`mail hook model-request`](/docs/reference/internal/mail-hook/model-request/) |
| Shell command is about to run | `PreToolUse` | `PreToolUse` | `PreToolUse` | [`gate bash`](/docs/reference/cli/gate/bash/) |

An idle Claude Code session is woken for mail by [`mail hook wait`](/docs/reference/internal/mail-hook/wait/), which runs in the background. Codex and Antigravity have no such hook, so `mail send` and `mail sweep` type a short nudge into their pane, and only when its input box is empty. The [Mail guide](/docs/guides/mail/#the-hooks) covers turns, verdicts and faults in detail.

The mail hooks do nothing in a pane that has no agent name or on a machine with no `[deployment]` table.

## Herdr plugin

The Herdr plugin forwards lifecycle events to the CLI:

| Herdr event | Command | Effect |
| --- | --- | --- |
| `pane.agent_status_changed` | [`role tab-title`](/docs/reference/internal/role-tab-title/) | Updates the tab label and reports blocked agents |
| `workspace.created`, `workspace.renamed`, `workspace.closed` | [`workspace sort`](/docs/reference/cli/workspace/sort/) | Sorts the local sidebar |

It looks for `herdarchy` on `PATH`, then in `~/.local/bin`, and does nothing when neither has it. To run the plugin from a local clone, use `herdr plugin link ./plugins/herdr`.

## Worker names follow the model

A Worker's name carries its engine, as in `worker-claude-fix-login`. When a Worker switches to a model that `[naming.engines]` maps to another engine, Herdarchy renames the role in herdr and in the store at the next hook or mail sweep. It leaves the name alone when the new name is taken or the role has an open handoff.

## Check that hooks run

```sh
herdarchy status --enforcers
```

This lists recent hook and gate events, and whether Codex still trusts the installed hooks. Codex asks you to approve the hooks again after they change. A session that was running at that time keeps its old approval, so restart it. Patrol reports these cases as `enforcer_down` and `hook_trust_stale`.
