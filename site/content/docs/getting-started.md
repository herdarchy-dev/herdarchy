---
title: Getting Started
description: Install Herdarchy and its plugins, create the local store, and spawn a first Lead and Worker.
weight: 1
prev: false
next: docs/guides/plugins-and-hooks
---

By the end of this page, a Meta agent that you talk to runs in herdr, and it can start a Lead for a project and hand it work.

Return to the [documentation index](/docs/) for the guides, architecture and command reference.

## Prerequisites

- macOS or Linux. The scheduled checks that `herdarchy service` installs need macOS.
- Go, at the version in [`go.mod`](https://github.com/herdarchy-dev/herdarchy/blob/main/go.mod) or later.
- [herdr](https://github.com/herdrdev/herdr) on `PATH`. The Herdr plugin needs version 0.9.5 or later.
- At least one agent CLI: Claude Code (`claude`), Codex (`codex`) or Antigravity (`agy`).

## Install the CLI

```sh
git clone https://github.com/herdarchy-dev/herdarchy
cd herdarchy
make build
mkdir -p ~/.local/bin
ln -s "$PWD/bin/herdarchy" ~/.local/bin/herdarchy
herdarchy --version
```

`make build` writes `bin/herdarchy`. The hooks call `herdarchy` by name, so it must be on the `PATH` of the shells in your herdr panes. Any directory on `PATH` works in place of `~/.local/bin`.

## Configure this machine

Create the config directory, then a `private.toml` that only you can read:

```sh
mkdir -p ~/.config/herdarchy
touch ~/.config/herdarchy/private.toml
chmod 600 ~/.config/herdarchy/private.toml
```

Put this in `private.toml`:

```toml
[deployment]
local_target = "local"

[targets.local]
machine_id = "local"

[naming.engines]
"claude-*" = "claude"
"gpt-*" = "codex"
"gemini-*" = "agy"
```

The first two tables name this machine's store. `[naming.engines]` maps model names to the engine part of a Worker's name, as in `worker-claude-fix-login`. Without it, `worker spawn` cannot name a Worker and refuses to start one. The [Store guide](/docs/guides/store/#deployment-config) lists the other deployment settings.

## Create the store

```console
$ herdarchy store init --target local
store_id   e3815630-2c73-48e4-b530-cce887568ed5
machine_id local
$ herdarchy status
store     e3815630-2c73-48e4-b530-cce887568ed5
machine   local
coverage  local available
```

Your store ID will differ. If a command fails here, look up its error code in the [Store guide](/docs/guides/store/#exit-status-and-error-codes). The guide also explains how to upgrade an existing store.

## Install the plugins

Install the hook plugin for each agent CLI that you use. The hooks deliver mail and check shell commands. Afterwards, restart any agent session that was already running, so that it loads the hooks. [Plugins and Hooks](/docs/guides/plugins-and-hooks/) describes what each one does.

### Claude Code

Run these inside Claude Code:

```text
/plugin marketplace add herdarchy-dev/herdarchy
/plugin install herdarchy@herdarchy
```

### Codex

```sh
codex plugin marketplace add herdarchy-dev/herdarchy --ref main
codex plugin add herdarchy@herdarchy
```

Approve the plugin's hooks when Codex asks.

### Antigravity

Run this from the clone:

```sh
agy plugin install ./plugins/antigravity
```

### Herdr

The Herdr plugin keeps tab labels current and sidebar workspaces sorted:

```sh
herdr plugin install herdarchy-dev/herdarchy/plugins/herdr
```

## Start Meta

Meta is the agent that you talk to. Start it yourself, in a herdr pane outside any Git checkout, for example with `claude`. Then find its pane ID and register it from another pane:

```sh
herdr agent list
herdarchy worker adopt meta --pane PANE_ID
```

Check the result with `herdarchy worker list --tree`.

## Spawn a Lead and a Worker

An agent spawns its own children, because Herdarchy takes the parent from the pane that runs the command. So ask Meta to start a Lead for your project. Meta runs:

```sh
herdarchy worker spawn --kind claude --as lead \
  --project example --repo ~/src/example \
  --ask "Fix the login bug and report the result." --due +1h
```

`--project` names the Lead, here `lead-example`. Always pass it from Meta: without it, the name comes from the directory that Meta runs in, not from `--repo`. The Lead opens in the repository's main herdr workspace. When the task needs a code change, the Lead starts a Worker in a Git worktree of its own:

```sh
herdarchy worker spawn --kind claude --engine claude --task fix-login \
  --implementation --repo ~/src/example --branch fix/login \
  --ask "Fix the login bug and add a test." --due +30m
```

`--engine` is needed only when neither `[worker] default_model` nor a `--model` argument after `--` names a model that `[naming.engines]` matches.

The Worker ends its turn with `DONE`, `BLOCKED` or `QUESTION`, and the Stop hook files that message as the answer to the Lead. An implementation Worker needs passing [evidence](/docs/guides/gates-and-evidence/#evidence) for its current commit before `DONE` is accepted. Afterwards the Lead closes the Worker with `herdarchy worker collect worker-claude-fix-login`.

## Schedule the checks

On macOS, install the LaunchAgent that finds unhandled mail and stalled agents every two minutes:

```sh
herdarchy service install
herdarchy service status
```

On Linux, run the same pass from a systemd timer or cron:

```sh
herdarchy mail sweep --every 2m --remotes --with-patrol --auto-cleanup
```

`--auto-cleanup` closes finished tabs and removes clean, merged worktrees. Omit it, or pass `--auto-cleanup=false` to `service install`, to do that by hand with [`herdarchy cleanup`](/docs/reference/cli/cleanup/).

## Next steps

- [Plugins and Hooks](/docs/guides/plugins-and-hooks/): how agent CLIs and Herdr call Herdarchy
- [Mail](/docs/guides/mail/): how asks are delivered, answered and set aside
- [Gates and Evidence](/docs/guides/gates-and-evidence/): what an agent must prove before it finishes or merges
- [Multiple Machines](/docs/guides/multiple-machines/): Leads and Workers on remote hosts
- [Store](/docs/guides/store/): protect, upgrade and troubleshoot the local store
