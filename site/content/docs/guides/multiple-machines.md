---
title: Multiple Machines
description: Run agents on remote herdr hosts with SSH mail relay and patrol, and keep workspaces sorted.
weight: 50
prev: docs/guides/handoffs
next: docs/guides/patrol
---

In a multi-machine setup, one coordinator machine runs Meta while Leads and Workers run on any remote host the coordinator can reach over SSH. Remote hosts run no Herdarchy daemon; the coordinator pushes outgoing mail to each host and pulls replies and patrol findings back over SSH.

## Add a host

Prepare the remote host, register it in herdr on the coordinator, and verify non-interactive SSH connectivity:

1. On the remote host, install `herdarchy`, initialize its local store, and install the agent plugins as described in [Getting Started](/docs/getting-started/). The coordinator searches for `herdarchy` in the host's mise shims, in `~/.local/bin`, and on `PATH`.

2. On the coordinator, register the host in herdr; run `herdr machine add --help` to see the required arguments. Herdarchy includes every machine that `herdr machine list` reports as enabled.

3. Confirm that SSH connects without interactive prompts. Herdarchy runs SSH in batch mode, so it cannot reach a host that prompts for a password or passphrase.

4. Verify coordinator-to-host connectivity with a dry-run patrol pass:

   ```sh
   herdarchy patrol --dry-run
   ```

## Mail between machines

Only Meta can send mail across machines, using `--machine` to address a role on a remote host:

```sh
herdarchy mail send --machine build-host --to lead-example --ask --due +1h "Run the benchmark."
```

If the target host cannot be reached, Herdarchy queues the outgoing message locally until connectivity returns, while replies and notes addressed to Meta wait on the remote host until the coordinator pulls them. The scheduled `mail sweep --remotes` command relays both directions automatically, or you can synchronize immediately:

```sh
herdarchy mail sync-remotes
```

Patrol notes filed for Meta on a remote host travel through the same relay and keep `patrol` as their sender. See [Mail Internals](/docs/architecture/mail-internals/#mail-between-machines) for delivery guarantees and retry behavior.

## Patrol across hosts

By default, `herdarchy patrol` inspects every enabled remote host unless you pass `--local-only`. Patrol distinguishes hosts it cannot reach (`ssh_unreachable`, `ssh_timeout`, `ssh_auth_failed`, `ssh_cert_expired`) from hosts that respond with agent or workspace problems, including active Lead sessions lasting 72 hours since role creation, re-spawn, or handoff. For a slow or heavily loaded host, raise the SSH connection timeout in `herdarchy.toml` or `private.toml`:

```toml
[remote]
connect_timeout_seconds = 30
```

`name_dropped` means a tracked role still occupies its pane, but its herdr name is empty and safe automatic restoration was unavailable. A normal patrol pass attempts to restore the name on that host when the local role, agent kind, live-name collision, and open-handoff checks are clear. `--dry-run` and `--check-clean` report the finding without changing the name. If it remains after a normal pass, restore it on that machine with:

```sh
herdarchy worker adopt ROLE --pane PANE_ID
```

Re-adopting the pane reconnects the role in herdr so pending mail can be delivered. See the [Patrol guide](/docs/guides/patrol/#findings) for the full list of local and remote findings.

## Workspace order

Herdarchy keeps the herdr workspace sidebar in a predictable order on both local and remote hosts. Preview or apply that order manually with `herdarchy workspace sort`:

```sh
herdarchy workspace sort --dry-run
herdarchy workspace sort --remotes
```

The sort places the active Meta workspace and its linked worktrees first, followed by any other home workspaces labeled `~` with their linked worktrees, and finally the remaining workspaces alphabetically by label with their linked worktrees. If Meta runs inside a `~` workspace, that workspace appears only once. By default, `herdarchy workspace sort` also sorts saved SSH machines (pass `--machines=false` to skip them), and `--remotes` sorts workspaces on every enabled remote host as well.

You rarely need to run `herdarchy workspace sort` manually. The [Herdr plugin](/docs/guides/plugins-and-hooks/#herdr-plugin) re-sorts the local sidebar whenever a workspace is created, renamed, or closed, and the scheduled mail sweep sorts it on every pass.

## Fix a misplaced Lead

If a Lead opens in the wrong workspace, inspect the planned layout and relocate the role to its repository workspace. Run `herdarchy tree plan` to print the corrective command for each misplaced role, then use `herdarchy role move` to move the Lead into place.
