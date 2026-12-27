---
title: Handoffs
description: Move the Meta or a Lead role to a new agent session or another agent engine without losing its open asks.
weight: 40
prev: docs/guides/gates-and-evidence
next: docs/guides/multiple-machines
---

A handoff transfers an active role to a new agent session without interrupting its place in the hierarchy. Use a handoff when Meta's context window has grown too long or when a Lead should continue on another agent engine. The role keeps its name, children, and open asks while only the backing pane changes, moving through four states:

| State       | Meaning                                                  |
| ----------- | -------------------------------------------------------- |
| `preparing` | The role's state is saved in a bundle; nothing has moved |
| `staged`    | The replacement agent is running in its own pane         |
| `committed` | The role belongs to the replacement                      |
| `aborted`   | The handoff was cancelled and the role did not change    |

## Hand over a role

Follow these four steps to move Meta or a Lead cleanly to a replacement session:

1. Save the role's current state into a handoff bundle. Notes are optional, though the replacement has no other record of the outgoing conversation:

   ```sh
   herdarchy handoff prepare --role lead-example --target-kind codex --notes-file notes.md
   ```

   The command prints the handoff ID and the path to the bundle, a private JSON file under `handoffs/` in the state root containing open asks, active children, and your notes.

2. Launch the replacement agent in a new tab with your `[worker]` defaults applied and stage the handoff:

   ```sh
   herdarchy handoff spawn --id ID [--profile NAME]
   ```

   Use `--profile NAME` to select private launch settings, or omit it to apply `[spawn.<target-kind>]`. A profile may set `launcher` to one absolute executable path; Herdarchy quotes it and its arguments, waits for the requested kind to become ready in the new pane, then sets and clears the temporary name before staging. A missing or non-executable launcher exits `2` before creating a tab. A failing `pre_command` leaves the handoff `preparing` and opens no tab. If the replacement agent is already running in its own pane, run `herdarchy handoff stage --id ID --pane PANE_ID` instead.

3. Wait for the outgoing agent to finish its active turn and let the replacement read the handoff bundle.

4. Commit the handoff from the replacement's pane, from the parent role, or from a shell outside herdr:

   ```sh
   herdarchy handoff commit --id ID [--keep-old]
   ```

When `herdarchy handoff commit` runs, Herdarchy moves the role's herdr name to the replacement pane and updates the local store. It then finds the outgoing pane's current tab and closes it if that tab contains no other panes; when other panes share the tab, it closes only the outgoing pane. From that point on, unread mail routes to the replacement agent. Use `--keep-old` to leave the outgoing pane open.

## When a commit is refused

Herdarchy refuses `herdarchy handoff commit` and exits with status `2` in three situations:

- **The outgoing agent runs the commit.** An agent cannot commit its own handoff.
- **The outgoing agent is still working.** Wait until its current turn finishes so a single turn is never split across two agents.
- **The replacement's pane is gone or runs a different agent kind.** Abort the handoff and prepare a new one.

If herdr fails while renaming the panes during a commit, Herdarchy restores the original names, leaves the store unchanged, and exits with status `75`. Once herdr recovers, you can retry the commit command.

If the outgoing pane is still present after the close attempt, commit exits with status `75` and identifies the pane and its current tab. The role binding is already committed, so inspect `herdr pane list` and remove only the outgoing pane that remains.

## Cancel or inspect a handoff

Before a handoff is committed, you can cancel it without affecting the active role or list all active and historical handoffs in the store:

```sh
herdarchy handoff abort --id ID
herdarchy handoff status --all
```

Running `herdarchy handoff abort --id ID` transitions an uncommitted handoff to `aborted` and leaves the outgoing agent in place. Running `herdarchy handoff status --all` displays every recorded handoff and its current state.

## Meta's tab

To keep Meta alone in the first tab of its workspace across handoffs, add the `[handoff]` table to `herdarchy.toml` or `private.toml`:

```toml
[handoff]
meta_first_tab = true
meta_tab_label = "Meta"
```

With these options enabled, every Meta handoff commit restores that layout by moving other panes out of the first tab as needed, unless another active Meta or Lead already holds it. In that case, Herdarchy leaves every pane in place and records Meta's live tab. The outgoing pane is then closed by default; `--keep-old` retains it, while other evicted panes stay in their new tabs. You can also enforce the same layout at any time with [`handoff arrange-meta`](/docs/reference/cli/handoff/arrange-meta/).
