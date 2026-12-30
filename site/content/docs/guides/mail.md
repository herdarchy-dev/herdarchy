---
title: Mail
description: Send and answer asks, forward questions, close messages, and schedule checks for mail no agent has handled.
weight: 20
prev: docs/guides/plugins-and-hooks
next: docs/guides/gates-and-evidence
---

Herdarchy mail routes asks, forwards, replies, and notes between named agent roles. Agent hooks deliver incoming mail to the recipient's pane and automatically file the final message of any turn that was shown an ask. Before using mail commands, initialize your local store as described in the [Store guide](/docs/guides/store/).

Each hook delivery folds older eligible notes from the same sender and non-empty task into a one-line ID summary before the newest note. Asks, forwards, replies, taskless notes, and QUESTION notes stay separate regardless of wake state, and folding saves the full, unfolded delivery in the private mail directory.

## Message kinds

Herdarchy supports four message kinds, each with distinct routing and wake behavior:

| Kind      | Use                                             | Effect                                                                               |
| --------- | ----------------------------------------------- | ------------------------------------------------------------------------------------ |
| `ask`     | Request an answer by a due time.                | Wakes the recipient.                                                                 |
| `forward` | Pass an open ask or forward up the role chain.  | The answer is relayed back down the chain.                                           |
| `reply`   | Answer an ask or forward.                       | The recipient can close the reply.                                                   |
| `note`    | Share information without asking for an answer. | Most notes do not wake the recipient; some system and consultation handoff notes do. |

## Send an ask or note

Use `herdarchy mail send` to open a time-bound ask or deliver an informational note to another role:

```sh
herdarchy mail send --to worker-example --ask --due +30m "Check the parser."
herdarchy mail send --to lead-example --note "The API moved to v2."
```

A marked consultation pane can hand work to `meta` or an active tracked role. The sender is derived from the pane ID and is not added to the tracked role list. Both handoff asks and notes wake the recipient so its normal hook can show the message:

```sh
herdarchy tab consult handoff --to meta --note "Please review the plan."
herdarchy tab consult handoff --to worker-example --ask --due +30m --file brief.md
```

Handoff bodies can come from inline arguments, standard input (`-`), or `--file PATH`.

Every `ask` requires a future `--due` value written as `+DURATION` or an RFC 3339 timestamp. Herdarchy refuses deadlines more than four hours ahead with `mail_invalid_due`, and notes do not accept `--due`. Repeat `--after REF` on an ask to hold it until prerequisites are satisfied; waiting asks do not wake recipients. Failed prerequisites surface as `dep_failed` and keep asks waiting; a prerequisite that changes after it was satisfied becomes stale. Valid refs include `ask:ID`, `task:ID`, `decision:KEY`, `evidence:ID`, `evidence:KIND:TARGET`, `pr:OWNER/REPO#N`, and provider-only slots `slot:claude`, `slot:codex`, `slot:agy`, or `slot:profile:NAME`. Slot asks release FIFO across Leads up to active engine/profile capacity; a zero cap pauses promotion without dropping queued asks. The `dep eval` command evaluates PR refs and releases eligible slots; `mail sweep` does the same and flushes pending relays. With `--machine LABEL`, a held ask stays on the coordinator until ready; Stop hooks queue its relay without waiting for SSH. Inspect waits and transitive blockers with `herdarchy tree show`; inspect edges with `herdarchy dep list`, add or remove them with `herdarchy dep add` and `herdarchy dep rm`. Use `herdarchy tree show --format mermaid` or `--format dot` to render the same dependencies and workflow state.

For example, a Mermaid view can show an ask waiting on a task prerequisite:

```mermaid
flowchart TD
  r0["worker-alpha<br/>tier=worker<br/>state=active<br/>blocks=1"]
  a0["ask-17<br/>state=waiting<br/>blocks=1"]
  d0["task#58;api"]
  a0 --> r0
  d0 -. "waiting, blocks=1" .-> a0
```

## Forward, reply and close

Once a message is open, you can escalate it up the hierarchy, answer it, or close it from the CLI:

```sh
herdarchy mail forward MESSAGE_ID --to meta
herdarchy mail reply MESSAGE_ID "Use option B."
herdarchy mail close MESSAGE_ID "This is no longer needed."
```

Each subcommand enforces who may act on a given message state:

- `mail forward` accepts an open ask or forward addressed to you and preserves the original text when you omit a body; only `meta` can forward to `user`.
- `mail reply` answers an open ask or forward and relays answers to a forward back down its open chain.
- `mail close` lets the sender withdraw an open ask or lets the recipient close an open reply or note; recipients cannot close an ask and must answer it instead.
- `mail send --re MESSAGE_ID "Answer"` provides a shortcut to reply to an open ask, or to close an open reply with a note.

## End a turn with a verdict

When a turn is shown an open ask, begin its first or last non-empty line with a verdict keyword so the Stop hook files the right message kind:

| Verdict                 | What Herdarchy files                                                                     |
| ----------------------- | ---------------------------------------------------------------------------------------- |
| `DONE`                  | A reply that answers the ask.                                                            |
| `BLOCKED` or `QUESTION` | A new ask to the original sender; the shown ask is set aside until that ask is answered. |

Any response without a verdict keyword is filed as a note. The first time a turn ends without a verdict, the Stop hook prompts once for a verdict; if the turn still ends without one, the hook sets the ask aside and notifies the sender. Once the follow-up ask has been filed, another `BLOCKED` or `QUESTION` on the same regular ask becomes a waking note (`wakes=1`); a verdict on an ask that was itself filed on a verdict stays a quiet note (`wakes=0`) to prevent loops. For a tracked implementation role, `DONE` requires passing evidence bound to the exact current HEAD or an explicit evidence waiver.

## The hooks

Each agent CLI wakes idle sessions for incoming mail through a different hook mechanism:

- **Claude Code:** `herdarchy mail hook wait` runs through `asyncRewake` and wakes an idle session whenever unread mail qualifies to wake it. If a session has lost that waiter, `mail sweep` nudges its idle pane instead, as described in [No waiter](/docs/guides/patrol/#no-waiter).
- **Codex and Antigravity (`agy`):** Because neither CLI provides a `wait` hook, Herdarchy nudges an idle or done pane only when its input box is empty. That nudge lets the Stop hook fire and display the mail, and the agent acts on the mail shown by the hook. Any command or hook that commits waking mail, including `mail hook stop` and `mail hook stopfailure`, sends this nudge to the recipients, and `mail sweep` retries it. One exception: the note that reports a recovered stuck turn wakes its recipient at the next sweep. The same oldest unread waking message can receive three nudges; the next attempt is blocked and produces one waking `enforcer_down` notice. The count resumes for a newer oldest unread message.
- Verified marked consultation panes receive the same nudge and hook delivery.

## Schedule the mail sweep

Run `herdarchy mail sweep` on a schedule to scan for unhandled mail and refresh the Inbox feed. Pass `--every` with your schedule interval so the feed can report when updates stall:

```sh
herdarchy mail sweep --every 2m
```

On macOS, `herdarchy service install --every 2m` installs a background LaunchAgent for this sweep; on Linux, schedule the command yourself with systemd or cron because Herdarchy runs no sweep unless scheduled. Each pass classifies unhandled mail by cause:

For local `blocked`, `leftover_tab`, and `past_due` episodes about an active Worker under an active Lead, the Lead gets a note first: a waking one for `past_due`, a quiet one for the others. If one remains open for 60 minutes, or the Worker/Lead relationship stops qualifying, the next pass sends a waking note to Meta. Patrol sends Meta one note per `lead_stale` episode when an active Lead session reaches 72 hours since role creation, re-spawn, or handoff. It advises a handoff or re-spawn, either of which resets the age.

| Cause          | What it reports                                                                                |
| -------------- | ---------------------------------------------------------------------------------------------- |
| `user_ask`     | An open ask or forward addressed to you.                                                       |
| `gone`         | An open ask is assigned to a role Herdr no longer lists.                                       |
| `past_due`     | An ask or reply is past due for a role that can still act; paused and ended roles are skipped. |
| `blocked`      | The recipient answered a shown ask with `BLOCKED` or `QUESTION`.                               |
| `unread`       | A waiting role has unread waking mail for two passes in a row.                                 |
| `silent`       | A waiting role has not filed a response the sender can act on.                                 |
| `hook_failure` | A waiting Codex pane needs hook approval. Approve the hooks, then restart it.                  |

These commands and sweep causes cover routine mail operations across roles. For the hook state machine, `StopFailure` and `Interrupt` muting, transient disconnect retries, the 8-Stop cap, and the internals of `wait` and the feed, see [Mail Internals](/docs/architecture/mail-internals/).
