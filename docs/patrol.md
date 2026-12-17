# Patrol

`herdarchy patrol` checks the agents on this machine and tells you which need attention: the Leads named in the config, and any agent that is blocked. It runs no LLM. One pass reads the live agents from `herdr agent list`, checks them, and notifies about each new problem.

Each run is one pass. Nothing in Herdarchy runs it on a schedule: see [Run on a schedule](#run-on-a-schedule).

## Terms

- **Lead**: an agent whose due token and status patrol checks, named by its herdr agent name in `patrol.leads`. Patrol checks every agent, Lead or not, for `blocked`.
- **Status**: the agent status that herdr reports, such as `working`, `idle`, `done` or `blocked`.
- **Due token**: pane metadata that a Lead sets on its own pane, `due` by default. It holds the Lead's next due time, a UTC time in exactly the form `YYYY-MM-DDTHH:MM:SSZ`, such as `2030-01-31T09:00:00Z`.
- **Episode**: one finding on one Lead or agent, open from the first pass that sees it to the first successful pass that sees the Lead or agent without it. Patrol notifies once per episode while it can write its state file. A pass that cannot write it exits 1, and the next pass notifies the same episodes again.

## Findings

| Finding | When | Notified |
| --- | --- | --- |
| `due_passed` | the due token holds a time that is now or earlier | on the first pass |
| `stalled` | the Lead is `idle`, `done` or `blocked` and has no due token | after `confirm_passes` passes |
| `stalled`, status `missing` | no live agent has the Lead's name | after `confirm_passes` passes |
| `invalid_due` | the due token is not in the form above | on the first pass |
| `blocked` | an agent, Lead or not, is `blocked` and has none of the findings above: it waits for someone at its pane, such as at a prompt of its own | after `confirm_passes` passes |

So a blocked Lead is `stalled` with no due token, and `blocked` while its due time is ahead. An agent with no name is shown as `pane:` and its pane ID, such as `pane:w1:p4`, where a name would be.

A due value with an offset, such as `+09:00`, or with fractional seconds is not in that form. The due findings do not depend on the status: a Lead that is `working` past its due time is reported too.

A Lead that waits for something sets a due time for when it expects to move on. Nothing else keeps an idle Lead from being reported as stalled.

A Lead that lost its name, stopped or finished looks the same: no live agent has its name. Its notification lists the panes of agents with no name, where a Lead that lost its name may be. It also asks you to remove a finished Lead from `patrol.leads`.

## Episodes

- An episode ends on the first successful pass that sees the Lead or agent without its finding, for example when it starts working or a stalled Lead sets a future due time. One that stalls or blocks again starts a new episode and is notified again.
- A new due value starts a new episode.
- A missing Lead has a stalled episode of its own. So a Lead that was notified as idle is notified again when it goes missing.
- A pass that finds the Lead missing leaves the Lead's other episodes open. When the Lead comes back with the same finding, it is not notified again.
- When a Lead is removed from `patrol.leads`, its episodes other than `blocked` end on the next successful pass.

## Publish a due time

A Lead publishes its next due time on its own pane, in UTC, and clears it when nothing is due:

```sh
herdr pane report-metadata "$HERDR_PANE_ID" --source lead-due --token due=2030-01-31T09:00:00Z
herdr pane report-metadata "$HERDR_PANE_ID" --source lead-due --clear-token due
```

Patrol reads the token from the Lead's entry in `herdr agent list`. An empty value counts as no due token.

## Configure

Patrol reads `herdarchy.toml` in the config directory, `$XDG_CONFIG_HOME/herdarchy` (default `~/.config/herdarchy`). Then it reads `private.toml` in the same directory, whose keys replace those of the first file. Either file may be missing. Keep environment-specific values such as agent names in `private.toml`.

Every key and its default:

```toml
[patrol]
leads = []                # agent names to check; a pass needs at least one
due_token = "due"         # pane metadata token that holds the due time
confirm_passes = 2        # passes that must see a stall or a block before it is notified

[notify]
title = "herdarchy"       # title of the herdr notification
queue_command = ""        # if set, run `<cmd> add --kind <kind> --from herdarchy -- <text>` instead
```

An unknown key or an invalid value, such as `confirm_passes = 0` or an empty `due_token`, stops patrol with exit status 1. The same holds for the `[deployment]`, `[targets]` and `[peer_routes]` tables of the [local store](store.md#deployment-config), which patrol checks too.

## Run a pass

```sh
herdarchy patrol --dry-run  # check and print only: no notification, no state written
herdarchy patrol            # check, notify, store episodes
herdarchy patrol --json     # print the result as JSON
```

With no Leads configured, patrol prints this on standard error, without calling herdr or writing a file:

```text
herdarchy patrol: no Leads to check; list agent names in patrol.leads in /home/you/.config/herdarchy/private.toml, or run patrol with the XDG_CONFIG_HOME that holds it
```

A pass then exits 1, so that a scheduled job that reads the wrong config does not report success. `--dry-run` only shows the line and exits 0.

For an example, take `leads = ["lead-a", "lead-b", "lead-c"]` and the default `confirm_passes = 2`:

- `lead-a` is idle with a due time that has passed.
- `lead-b` is idle with no due time.
- No live agent is named `lead-c`, while an agent with no name runs in pane `w1:p3`.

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

Each line shows the finding, the Lead or agent, its pane, its status, the due value or the panes of agents with no name, and the episode's outcome:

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

## JSON output

`--json` prints one JSON object instead of the lines:

- `checked_at`: the time of the pass, in the due time form.
- `dry_run`: `true` for `--dry-run`.
- `findings`: one object per finding, with `kind`, `lead`, `pane_id`, `status` and, for the due findings, `due`. `lead` is the name of the Lead or agent, or `pane:` and the pane ID for an agent with no name.
- `missing_leads`: the configured Leads that no live agent has the name of.
- `unnamed_panes`: the panes of live agents with no name.
- `episodes`: one object per finding, in the same order. Each has `key`, `kind`, `lead`, `first_seen`, `last_checked`, `passes`, `outcome` and, for the due findings, `due`. It also has `notified_at` once it was notified, and `error` when its notification failed.
- `closed`: the keys of the episodes that ended in this pass.

An episode's key is `local/LEAD/KIND`, where LEAD is its `lead`, followed by `/DUE` for the due findings and by `/missing` for a missing Lead: for example `local/lead-c/stalled/missing` or `local/pane:w1:p4/blocked`.

## Notifications

By default each notification is shown with `herdr notification show TITLE --body TEXT`, where TITLE is `notify.title`. These are the notifications of the two passes above, run five minutes apart:

```text
lead-a passed its due time 2024-01-31T09:00:00Z (status idle). First seen 2026-12-17T01:18:20Z, last checked 2026-12-17T01:18:20Z.
lead-b is stalled: status idle and no due time. First seen 2026-12-17T01:18:20Z, last checked 2026-12-17T01:23:20Z.
lead-c is missing: no live agent has that name. Panes of agents with no name: w1:p3. If lead-c has finished, remove it from patrol.leads. First seen 2026-12-17T01:18:20Z, last checked 2026-12-17T01:23:20Z.
```

A `blocked` notification names the pane, and says so when the agent has no name:

```text
worker-a is blocked in pane w1:p4: it waits for someone there. First seen 2026-12-17T01:18:20Z, last checked 2026-12-17T01:23:20Z.
An agent with no name is blocked in pane w1:p5: it waits for someone there. First seen 2026-12-17T01:18:20Z, last checked 2026-12-17T01:23:20Z.
```

An `invalid_due` notification quotes the value:

```text
lead-x has an invalid due value "2030-01-31T09:00:00+09:00"; expected a UTC time like 2030-01-31T09:00:00Z. First seen 2026-12-17T01:18:20Z, last checked 2026-12-17T01:18:20Z.
```

When `notify.queue_command` is set, patrol runs `<queue_command> add --kind <finding> --from herdarchy -- <text>` instead. `queue_command` names one program, a path or a name on `PATH`. Patrol starts it directly with these arguments, not through a shell.

An episode is marked notified only after delivery succeeds. A failed notification is retried on the next pass, and the error names how many of the notifications of the pass failed.

Each call to `herdr` or to the queue command is stopped after 40 seconds and counts as failed.

## Run on a schedule

Run `herdarchy patrol` every few minutes, for example from launchd, a systemd timer or cron. The job needs `herdr` on its `PATH`. It also needs the same `XDG_CONFIG_HOME` and `XDG_STATE_HOME` as your shell, if you set them.

## State

Patrol keeps its open episodes in the patrol state file, `$XDG_STATE_HOME/herdarchy/patrol.json` (default `~/.local/state/herdarchy/patrol.json`). A `state_root` in the [deployment config](store.md#deployment-config) moves the store, not this file.

- A pass creates the directory with mode `0700` if needed.
- Each pass holds an exclusive lock on `patrol.lock` beside the file, so passes never interleave. A pass that waits for another pass's lock stops on an interrupt.
- A pass replaces the file by atomic rename.
- A state file that cannot be parsed, or that lacks the `episodes` list or a field a pass always writes, stops the pass with exit status 1 and is left untouched. The error names the file: fix it or remove it.
- If herdr cannot be read, the pass leaves the state file unchanged.

## Exit status

| Code | Meaning |
| --- | --- |
| 0 | done; with `--dry-run`, also when no Leads are configured |
| 1 | an error, listed below |
| 75 | herdr could not be read, or a notification failed; run again later |

Exit status 1 means one of these:

- bad arguments;
- no Leads configured, without `--dry-run`;
- bad config;
- no config or state directory: neither `XDG_CONFIG_HOME` (or `XDG_STATE_HOME`) nor `HOME` is an absolute path;
- the state file could not be read, parsed or written;
- the report could not be written;
- SIGINT or SIGTERM while waiting for another pass's lock.

After a failed notification, patrol still prints the report and stores the episodes.

`--help` and argument errors write no files. Help (`help`, `-h` or `--help`) prints to standard output and exits 0, also when other words that are not flags follow it. See the command line conventions in [design.md](design.md).
