# Patrol

`herdarchy patrol` checks the Leads on this machine and tells you which need attention. It runs no LLM. One pass reads the live agents from `herdr agent list`, checks each Lead named in the config, and notifies once about each new problem. Run it on a schedule.

## Terms

- **Lead**: an agent that patrol checks, named by its herdr agent name in `patrol.leads`. Other agents are ignored.
- **Status**: the agent status that herdr reports, such as `working`, `idle`, `done` or `blocked`.
- **Due token**: pane metadata that a Lead sets on its own pane, `due` by default. It holds the Lead's next due time, a UTC time in exactly the form `YYYY-MM-DDTHH:MM:SSZ`, such as `2030-01-31T09:00:00Z`.
- **Episode**: one finding on one Lead, open from the first pass that sees it to the first successful pass that sees the Lead without it. Patrol notifies once per episode.

## Findings

| Finding | When | Notified |
| --- | --- | --- |
| `due_passed` | the due token holds a time that has passed | on the first pass |
| `stalled` | the Lead is `idle`, `done` or `blocked` and has no due token | after `confirm_passes` passes |
| `stalled`, status `missing` | no live agent has the Lead's name | after `confirm_passes` passes |
| `invalid_due` | the due token is not in the form above, for example with an offset or fractional seconds | on the first pass |

A Lead that waits for something sets a due time for when it expects to move on. Nothing else keeps an idle Lead from being reported as stalled.

A Lead that lost its name, stopped or finished looks the same: no live agent has its name. Its notification lists the panes of agents with no name, where a Lead that lost its name may be, and asks to remove a finished Lead from `patrol.leads`.

## Episodes

- An episode ends on the first successful pass that sees the Lead without its finding, for example when the Lead starts working or sets a future due time. A Lead that stalls again starts a new episode and is notified again.
- A new due value starts a new episode.
- A missing Lead has a stalled episode of its own. So a Lead that was notified as idle is notified again when it goes missing.
- A pass that finds the Lead missing leaves the Lead's other episodes open. When the Lead comes back with the same stall or the same due time, it is not notified again.
- The episodes of a Lead removed from `patrol.leads` end on the next successful pass.

## Publish a due time

A Lead publishes its next due time on its own pane, in UTC, and clears it when nothing is due:

```sh
herdr pane report-metadata "$HERDR_PANE_ID" --source lead-due --token due=2030-01-31T09:00:00Z
herdr pane report-metadata "$HERDR_PANE_ID" --source lead-due --clear-token due
```

## Configure

Patrol reads `$XDG_CONFIG_HOME/herdarchy/herdarchy.toml`, then `private.toml` in the same directory, whose keys replace those of the first file. Keep environment-specific values such as agent names in `private.toml`.

```toml
[patrol]
leads = ["lead-a"]        # agent names to check; empty means nothing to do
due_token = "due"         # pane metadata token that holds the due time
confirm_passes = 2        # passes that must see a stall before it is notified

[notify]
title = "herdarchy"       # title of the herdr notification
queue_command = ""        # if set, run `<cmd> add --kind <kind> --from herdarchy -- <text>` instead
```

An unknown key or an invalid value stops patrol with exit status 1.

## Run a pass

```sh
herdarchy patrol --dry-run  # check and print only: no notification, no state written
herdarchy patrol            # check, notify, store episodes
herdarchy patrol --json     # print the result as JSON
```

With no Leads configured, patrol says so on standard error and exits 0 without calling herdr.

For example, with `leads = ["lead-a", "lead-b", "lead-c"]` and the default `confirm_passes = 2`: `lead-a` is idle with a due time that has passed, `lead-b` is idle with no due time, and no live agent is named `lead-c`, while an agent with no name runs in pane `w1:p3`.

```console
$ herdarchy patrol --dry-run
due_passed  lead-a  w1:p1  idle     due=2024-01-31T09:00:00Z  would_notify
stalled     lead-b  w1:p2  idle     pending
stalled     lead-c  -      missing  unnamed=w1:p3  pending
$ herdarchy patrol
due_passed  lead-a  w1:p1  idle     due=2024-01-31T09:00:00Z  notified
stalled     lead-b  w1:p2  idle     pending
stalled     lead-c  -      missing  unnamed=w1:p3  pending
$ herdarchy patrol
due_passed  lead-a  w1:p1  idle     due=2024-01-31T09:00:00Z  notified_before
stalled     lead-b  w1:p2  idle     notified
stalled     lead-c  -      missing  unnamed=w1:p3  notified
```

Each line shows the finding, the Lead, its pane, its status, the due value or the panes of agents with no name, and the episode's outcome:

| Outcome | Meaning |
| --- | --- |
| `pending` | seen, but not on enough passes yet |
| `would_notify` | a notification is due; `--dry-run` sends none |
| `notified` | notified in this pass |
| `notified_before` | notified in an earlier pass |
| `failed` | the notification could not be delivered; the next pass tries again |

A line `closed KEY` reports an episode that ended in this pass. A pass with nothing to show prints `nothing to report`.

`--dry-run` reads the stored episodes without taking the lock and writes nothing, so it shows what the next pass would do.

Lead names, statuses and pane IDs that hold control characters, such as a newline or a terminal escape, are printed and notified as quoted strings.

## Notifications

By default each notification is shown with `herdr notification show TITLE --body TEXT`, where TITLE is `notify.title`. The notifications of the third pass above:

```text
lead-b is stalled: status idle and no due time. First seen 2026-12-17T01:18:20Z, last checked 2026-12-17T01:18:20Z.
lead-c is missing: no live agent has that name. Panes of agents with no name: w1:p3. If lead-c has finished, remove it from patrol.leads. First seen 2026-12-17T01:18:20Z, last checked 2026-12-17T01:18:20Z.
```

When `notify.queue_command` is set, patrol runs `<queue_command> add --kind <finding> --from herdarchy -- <text>` instead. `queue_command` names one program, a path or a name on `PATH`. Patrol starts it directly with these arguments, not through a shell.

An episode is marked notified only after delivery succeeds. A failed notification is retried on the next pass, and the error names how many of the notifications of the pass failed.

## Run on a schedule

Run `herdarchy patrol` every few minutes, for example from launchd, a systemd timer or cron. The job needs `herdr` on its `PATH`, and the same `XDG_CONFIG_HOME` and `XDG_STATE_HOME` as your shell if you set them.

## State

Patrol keeps its open episodes in the patrol state file, `$XDG_STATE_HOME/herdarchy/patrol.json`.

- A pass creates the directory with mode `0700` if needed.
- Each pass holds an exclusive lock on `patrol.lock` beside the file, so passes never interleave. A pass that waits for another pass's lock stops on an interrupt.
- A pass replaces the file by atomic rename.
- A state file that cannot be parsed, or that lacks the `episodes` list or a field a pass always writes, stops the pass with exit status 1 and is left untouched.
- If herdr cannot be read, the pass leaves the state file unchanged.

## Exit status

| Code | Meaning |
| --- | --- |
| 0 | done, or no Leads configured |
| 1 | bad arguments, bad config, unreadable state file, the report could not be written, or SIGINT or SIGTERM while waiting for another pass's lock |
| 75 | herdr could not be read, or a notification failed; run again later |

`--help` and argument errors write no files. Help (`help`, `-h` or `--help`) prints to standard output and exits 0, also when other words that are not flags follow it. See the command line conventions in [design.md](design.md).
