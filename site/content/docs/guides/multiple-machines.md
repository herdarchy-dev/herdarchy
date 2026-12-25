---
title: Multiple Machines
description: Run agents on remote herdr hosts with SSH mail relay and patrol, and keep workspaces sorted.
weight: 50
prev: docs/guides/handoffs
next: docs/guides/patrol
---

One machine, the coordinator, runs Meta. Leads and Workers can run on any host that the coordinator reaches over SSH. Remote hosts run no Herdarchy daemon: the coordinator pulls from them and pushes to them.

## Add a host

1. On the host, install `herdarchy`, create its store, and install the agent plugins, as in [Getting Started](/docs/getting-started/). The coordinator looks for `herdarchy` in the host's mise shims, in `~/.local/bin`, and on `PATH`.

2. On the coordinator, save the host in herdr. `herdr machine add --help` lists the arguments. Herdarchy uses every machine that `herdr machine list` shows as enabled.

3. Check that SSH works without a prompt. Herdarchy connects in batch mode, so it cannot use a host that asks for a password or a passphrase.

4. Check the host:

   ```sh
   herdarchy patrol --dry-run
   ```

## Mail between machines

Only Meta sends mail to another machine:

```sh
herdarchy mail send --machine build-host --to lead-example --ask --due +1h "Run the benchmark."
```

If the host cannot be reached, the message stays queued. Mail to Meta waits on the remote host until the coordinator pulls it. The scheduled `mail sweep --remotes` does both, and you can do it at once:

```sh
herdarchy mail sync-remotes
```

A note that patrol filed for Meta on a remote host is pulled in the same way and still shows `patrol` as its sender. [Mail Internals](/docs/architecture/mail-internals/#mail-between-machines) describes delivery and retries.

## Patrol across hosts

`herdarchy patrol` checks every enabled host unless you pass `--local-only`. It separates a host that it cannot reach (`ssh_unreachable`, `ssh_timeout`, `ssh_auth_failed`, `ssh_cert_expired`) from one that answers but has a problem.

Raise the connection timeout for a slow or heavily loaded host:

```toml
[remote]
connect_timeout_seconds = 30
```

One finding needs a command from you. `name_dropped` means that a role still occupies its pane but its herdr name is empty, so its mail cannot be delivered. Give the name back on the machine where the role runs:

```sh
herdarchy worker adopt ROLE --pane PANE_ID
```

The [Patrol guide](/docs/guides/patrol/#findings) lists every finding.

## Workspace order

```sh
herdarchy workspace sort --dry-run
herdarchy workspace sort --remotes
```

The active Meta workspace and its linked worktrees come first. Other home workspaces labeled `~` follow, each with its linked worktrees; remaining workspaces follow by label with their linked worktrees. If Meta is in a `~` workspace, it appears only once. The command also sorts saved SSH machines unless you pass `--machines=false`. `--remotes` sorts the workspaces on enabled hosts as well. Patrol exempts `~` from `empty_shell_workspace`, keeps its smallest idle bare-shell tab as an anchor, and reports later idle shell tabs as `empty_shell_tab`.

You rarely need to run it. The [Herdr plugin](/docs/guides/plugins-and-hooks/#herdr-plugin) sorts the local sidebar when a workspace is created, renamed or closed, and the mail sweep sorts it at each pass.

To move a Lead that opened in the wrong workspace, use `herdarchy role move`. `herdarchy tree plan` prints the command for each misplaced role.
