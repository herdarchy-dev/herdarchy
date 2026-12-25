---
title: Getting Started
description: Install Herdarchy and its plugins, create the local store, and spawn a first Lead and Worker.
weight: 1
prev: false
next: docs/guides/plugins-and-hooks
---

By the end of this guide, you will have a Meta agent running in herdr that can start a project Lead and hand off scoped work to a Worker. If you are looking for task guides, architecture notes, or command flags instead of initial setup, visit the [documentation index](/docs/).

## Prerequisites

Before installing Herdarchy, make sure your machine meets these requirements:

- macOS or Linux. The scheduled checks installed by `herdarchy service` require macOS.
- Go, at the version specified in [`go.mod`](https://github.com/herdarchy-dev/herdarchy/blob/main/go.mod) or later.
- [herdr](https://github.com/herdrdev/herdr) on `PATH`. The Herdr plugin requires version 0.9.5 or later.
- At least one supported agent CLI: Claude Code (`claude`), Codex (`codex`), or Antigravity (`agy`).

## Install the CLI

Clone the repository, build the `herdarchy` binary, and link it into a directory on your shell `PATH`:

```sh
git clone https://github.com/herdarchy-dev/herdarchy
cd herdarchy
make build
mkdir -p ~/.local/bin
ln -s "$PWD/bin/herdarchy" ~/.local/bin/herdarchy
herdarchy --version
```

The `make build` target writes the compiled binary to `bin/herdarchy`. Because agent hooks invoke `herdarchy` by name, the binary must be on the `PATH` used by shells inside your herdr panes; any directory on `PATH` works in place of `~/.local/bin`.

## Configure this machine

Herdarchy reads its local target identity and Worker naming rules from `private.toml`. Create the configuration directory and a `private.toml` file readable only by your user:

```sh
mkdir -p ~/.config/herdarchy
touch ~/.config/herdarchy/private.toml
chmod 600 ~/.config/herdarchy/private.toml
```

Add the local deployment target and engine name mappings to `private.toml`:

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

The `[deployment]` and `[targets.local]` tables name this machine's store, while `[naming.engines]` maps model patterns to the engine segment of a Worker name such as `worker-claude-fix-login`. Without `[naming.engines]`, `worker spawn` cannot construct a Worker name and refuses to launch the agent. See the [Store guide](/docs/guides/store/#deployment-config) for additional deployment settings.

## Create the store

Initialize the local SQLite store for your `local` target and confirm that Herdarchy can open it:

```console
$ herdarchy store init --target local
store_id   e3815630-2c73-48e4-b530-cce887568ed5
machine_id local
$ herdarchy status
store     e3815630-2c73-48e4-b530-cce887568ed5
machine   local
coverage  local available
```

Your generated `store_id` will differ from the example above. If either command fails, look up its error code in the [Store guide](/docs/guides/store/#exit-status-and-error-codes), which also covers upgrading an existing store.

## Install the plugins

Install the hook plugin for every agent CLI you use so Herdarchy can deliver mail and enforce shell command gates. After installing a plugin, restart any running agent sessions so they load the new hooks. See [Plugins and Hooks](/docs/guides/plugins-and-hooks/) for a full breakdown of what each hook does.

### Claude Code

Run these marketplace commands inside a Claude Code session:

```text
/plugin marketplace add herdarchy-dev/herdarchy
/plugin install herdarchy@herdarchy
```

### Codex

Add the Herdarchy marketplace and install the plugin from your shell, then approve the plugin's hooks when Codex prompts you:

```sh
codex plugin marketplace add herdarchy-dev/herdarchy --ref main
codex plugin add herdarchy@herdarchy
```

### Antigravity

Install the Antigravity plugin directly from your local clone of the repository:

```sh
agy plugin install ./plugins/antigravity
```

### Herdr

Install the Herdr plugin so Herdarchy can maintain agent tab labels and keep sidebar workspaces sorted:

```sh
herdr plugin install herdarchy-dev/herdarchy/plugins/herdr
```

## Start Meta

Meta is the top-level agent that you talk to directly. Launch Meta yourself—for example with `claude`—in a herdr pane outside any Git checkout, then locate its pane ID and adopt it from another pane:

```sh
herdr agent list
herdarchy worker adopt meta --pane PANE_ID
```

Adopting the pane registers Meta as the root of your role tree in the local store. Run `herdarchy worker list --tree` to confirm that Meta appears as expected.

## Spawn a Lead and a Worker

Each agent spawns its own children because Herdarchy determines the parent role from the pane running the command. Ask Meta to start a Lead for your project; Meta runs:

```sh
herdarchy worker spawn --kind claude --as lead \
  --project example --repo ~/src/example \
  --ask "Fix the login bug and report the result." --due +1h
```

The `--project` flag names the Lead `lead-example` and should always be passed from Meta, because omitting it causes Herdarchy to derive the name from Meta's working directory rather than `--repo`. The Lead opens in the repository's main herdr workspace. When a task requires code changes, the Lead spawns a Worker in its own dedicated Git worktree:

```sh
herdarchy worker spawn --kind claude --engine claude --task fix-login \
  --implementation --repo ~/src/example --branch fix/login \
  --ask "Fix the login bug and add a test." --due +30m
```

In this command, `--engine` sets the engine segment of the Worker's name (`worker-claude-fix-login`). You only need to pass `--engine` when neither `[worker] default_model` nor a `--model` argument after `--` specifies a model matched by `[naming.engines]`.

When the Worker finishes its turn, it begins its final message with `DONE`, `BLOCKED`, or `QUESTION`, and the Stop hook files that message as the answer to its Lead. An implementation Worker must record passing [evidence](/docs/guides/gates-and-evidence/#evidence) for its current commit before `DONE` is accepted. Once the work is complete, the Lead closes the Worker with `herdarchy worker collect worker-claude-fix-login`.

## Schedule the checks

Schedule periodic sweeps so Herdarchy surfaces unhandled mail and stalled agents automatically. On macOS, install and verify the LaunchAgent that runs every two minutes:

```sh
herdarchy service install
herdarchy service status
```

On Linux, schedule the equivalent pass through a systemd timer or cron job:

```sh
herdarchy mail sweep --every 2m --remotes --with-patrol --auto-cleanup
```

The `--auto-cleanup` flag closes finished tabs and removes clean, merged worktrees automatically. Omit `--auto-cleanup`, or pass `--auto-cleanup=false` to `herdarchy service install`, if you prefer to run [`herdarchy cleanup`](/docs/reference/cli/cleanup/) manually.

## Next steps

Once Meta, a Lead, and a Worker are running, continue with the guides to learn how each part of the workflow operates:

- [Plugins and Hooks](/docs/guides/plugins-and-hooks/): how agent CLIs and Herdr call Herdarchy
- [Mail](/docs/guides/mail/): how asks are delivered, answered, and set aside
- [Gates and Evidence](/docs/guides/gates-and-evidence/): what an agent must prove before it finishes or merges
- [Multiple Machines](/docs/guides/multiple-machines/): Leads and Workers on remote hosts
- [Store](/docs/guides/store/): protect, upgrade, and troubleshoot the local store
