---
title: Handoffs
description: Move the Meta or a Lead role to a new agent session or another agent engine without losing its open asks.
weight: 40
prev: docs/guides/gates-and-evidence
next: docs/guides/multiple-machines
---

A handoff moves a role to a new agent. Use one when Meta's session has grown too long, or when a Lead should continue on another engine. The role keeps its name, children and open asks; only the pane behind it changes.

| State       | Meaning                                                  |
| ----------- | -------------------------------------------------------- |
| `preparing` | The role's state is saved in a bundle; nothing has moved |
| `staged`    | The replacement agent is running in its own pane         |
| `committed` | The role belongs to the replacement                      |
| `aborted`   | The handoff was cancelled and the role did not change    |

## Hand over a role

1. Save the role's state. Notes are optional, but the replacement has no other record of the conversation.

   ```sh
   herdarchy handoff prepare --role lead-example --target-kind codex --notes-file notes.md
   ```

   The command prints the handoff ID and the path of the bundle, a private JSON file under `handoffs/` in the state root. It holds the open asks, the active children and your notes.

2. Start the replacement. This opens a new tab, applies the `[worker]` defaults, and stages the handoff:

   ```sh
   herdarchy handoff spawn --id ID
   ```

   If the replacement already runs in a pane of its own, use `herdarchy handoff stage --id ID --pane PANE_ID` instead.

3. Let the outgoing agent end its turn, and let the replacement read the bundle.

4. Commit from the replacement's pane, from the parent, or from a shell outside herdr:

   ```sh
   herdarchy handoff commit --id ID
   ```

The commit moves the role's name to the replacement's pane, then updates the store. Unread mail then goes to the replacement.

## When a commit is refused

- **The outgoing agent runs it.** An agent cannot commit its own handoff.
- **The outgoing agent is still working.** Wait until its turn ends, so that one turn is not split between two agents.
- **The replacement's pane is gone or runs another agent kind.** Abort, then prepare a new handoff.

These exit with status 2. If herdr fails to rename an agent, the commit restores the names, leaves the store as it was, and exits 75. You can then try again.

To cancel before the commit, run `herdarchy handoff abort --id ID`. `herdarchy handoff status --all` lists past handoffs.

## Meta's tab

To keep Meta alone in the first tab of its workspace, set this in `herdarchy.toml` or `private.toml`:

```toml
[handoff]
meta_first_tab = true
meta_tab_label = "Meta"
```

A handoff commit then restores that layout. Other panes in the tab move to new tabs and are not closed. [`handoff arrange-meta`](/docs/reference/cli/handoff/arrange-meta/) applies it at any time.
