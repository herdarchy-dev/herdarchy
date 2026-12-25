---
title: Mail
description: Send and answer asks, forward questions, close messages, and schedule checks for mail no agent has handled.
weight: 20
prev: docs/guides/plugins-and-hooks
next: docs/guides/gates-and-evidence
---

Herdarchy mail carries asks, replies and notes between named agent roles. Hooks show mail to agents and file the last message of a turn that was shown an ask.
Set up the local store first; see the [Store guide](/docs/guides/store/).

## Message kinds

| Kind      | Use                                             | Effect                                                      |
| --------- | ----------------------------------------------- | ----------------------------------------------------------- |
| `ask`     | Request an answer by a due time.                | Wakes the recipient.                                        |
| `forward` | Pass an open ask or forward up the role chain.  | The answer is relayed back down the chain.                  |
| `reply`   | Answer an ask or forward.                       | The recipient can close the reply.                          |
| `note`    | Share information without asking for an answer. | Most notes do not wake the recipient; some system notes do. |

## Send an ask or note

```sh
herdarchy mail send --to worker-example --ask --due +30m "Check the parser."
herdarchy mail send --to lead-example --note "The API moved to v2."
```

An ask needs a future `--due` time, written as `+DURATION` or an RFC 3339 timestamp. It must be no more than four hours ahead; a longer due time is refused with `mail_invalid_due`. Notes do not take `--due`.

## Forward, reply and close

```sh
herdarchy mail forward MESSAGE_ID --to meta
herdarchy mail reply MESSAGE_ID "Use option B."
herdarchy mail close MESSAGE_ID "This is no longer needed."
```

- `mail forward` accepts an open ask or forward addressed to you. If you omit the body, Herdarchy keeps the original text. Only `meta` can forward to `user`.
- `mail reply` answers an open ask or forward. Replying to a forward relays the answer down its open chain.
- `mail close` withdraws an ask when run by its sender. The recipient cannot close an ask; it answers it instead. The recipient can close an open reply or note.
- `mail send --re MESSAGE_ID "Answer"` is a shortcut to reply to an ask. On an open reply, `--re` closes it with a note.

## End a turn with a verdict

When a turn was shown an ask, start its last or first non-empty line with one of these words:

| Verdict                 | What Herdarchy files                                                                     |
| ----------------------- | ---------------------------------------------------------------------------------------- |
| `DONE`                  | A reply that answers the ask.                                                            |
| `BLOCKED` or `QUESTION` | A new ask to the original sender; the shown ask is set aside until that ask is answered. |

Other text is filed as a note. The first time, the hook asks once for a verdict; if the turn still ends without one, it sets the ask aside and notifies the sender. For a tracked implementation role, `DONE` requires passing evidence bound to the exact current HEAD, or an explicit evidence waiver.

## The hooks

- **Claude Code:** `herdarchy mail hook wait` runs through `asyncRewake` and wakes an idle session when unread mail can wake it.
- **Codex and Antigravity (`agy`):** there is no `wait` hook. Herdarchy nudges an idle or done pane only when its input box is empty. The nudge makes room for the Stop hook to show the mail; the agent follows the mail shown by that hook.

## Schedule the mail sweep

`herdarchy mail sweep` runs one pass and updates the Inbox feed for mail no role is acting on. Schedule it with a timer or cron and pass the interval so the feed can report when updates stop:

```sh
herdarchy mail sweep --every 2m
```

On macOS, `herdarchy service install --every 2m` installs the scheduled background service. The repository does not run a sweep unless you schedule one.

| Cause          | What it reports                                                                   |
| -------------- | --------------------------------------------------------------------------------- |
| `user_ask`     | An open ask or forward addressed to you.                                          |
| `gone`         | An open ask is assigned to a role Herdr no longer lists.                          |
| `past_due`     | An ask is unanswered or a reply is still open past its due time.                  |
| `blocked`      | The recipient answered a shown ask with `BLOCKED` or `QUESTION`.                  |
| `unread`       | A waiting role has unread waking mail for two passes in a row.                    |
| `silent`       | A waiting role has not filed a response the sender can act on.                    |
| `hook_failure` | A waiting Codex pane shows the exact hook approval failure. Restart that session. |

For the hook state machine, `StopFailure` and `Interrupt` muting, transient disconnect retries, the 8-Stop cap, and the internals of `wait` and the feed, see [Mail Internals](/docs/architecture/mail-internals/).
