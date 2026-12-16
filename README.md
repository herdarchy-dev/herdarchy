# herdarchy

*Herd your herds.*

Hierarchical multi-agent orchestration powered by [herdr](https://github.com/herdrdev/herdr).

Herdarchy coordinates teams of coding agents that run in herdr panes: a Meta orchestrator, the Task Leads it oversees, and the Workers each Lead delegates to. Its rule is **LLM decides. Herdarchy enforces. herdr executes.** Agents make the judgment calls; Herdarchy runs the deterministic checks around them; herdr owns the terminals and agent processes. See [docs/design.md](docs/design.md).

## Status

Pre-alpha. The only command is `herdarchy patrol`, which watches local Leads. The command line, config keys and file formats may change without notice.

## Build

You need Go (the version in `go.mod`), and `herdr` on `PATH` at run time. Herdarchy runs on macOS and Linux.

```sh
make build   # writes bin/herdarchy
make check   # gofmt, go vet, go test -race
```

## Development

CI runs `make check` on Ubuntu. macOS is checked on a Mac with `make signoff`, which needs the [gh-signoff](https://github.com/basecamp/gh-signoff) extension (`gh extension install basecamp/gh-signoff`). It refuses a dirty worktree or a HEAD that is not the pushed head of its upstream branch on `origin`, runs `make check`, stops if HEAD or any file changed meanwhile, and records the result as the `signoff/local` commit status of that commit. A pull request is ready to merge when CI passes and `signoff/local` is success, both on its exact head commit.

## `herdarchy patrol`

One pass reads `herdr agent list` and checks each Lead named in the config:

| Finding | When | Notified |
| --- | --- | --- |
| `due_passed` | the Lead's `due` token holds a time that has passed | on the first pass |
| `stalled` | the Lead is `idle` or `done` and has no `due`, or no live agent has its name (status `missing`) | after `confirm_passes` passes in a row |
| `invalid_due` | the `due` token is not a UTC time like `2030-01-31T09:00:00Z` | on the first pass |

Each finding is notified once per episode. An episode ends on the first successful pass that sees the Lead without it: the Lead starts working or sets a future `due`. A new `due` value starts a new episode. A configured Lead that no live agent has the name of is `stalled` with status `missing`, since a Lead that lost its name, stopped or finished looks the same: the notification lists the panes of agents with no name and asks to remove a finished Lead from `patrol.leads`. A missing pass continues the Lead's stall, and its `due_passed` and `invalid_due` episodes stay open, so the same `due` is not notified again when the Lead comes back. The episodes of a Lead removed from `patrol.leads` end on the next successful pass.

```sh
herdarchy patrol            # check, notify, store episodes
herdarchy patrol --dry-run  # check and print only: no notification, no state written
herdarchy patrol --json     # print the result as JSON
```

Run it on a schedule, for example every few minutes from launchd, a systemd timer or cron.

A Lead publishes its next due time as pane metadata, in UTC. A Lead that waits for something sets a `due` for when it expects to move on: nothing else keeps an idle Lead from being reported as stalled.

```sh
herdr pane report-metadata "$HERDR_PANE_ID" --source lead-due --token due=2030-01-31T09:00:00Z
herdr pane report-metadata "$HERDR_PANE_ID" --source lead-due --clear-token due
```

### Configuration

Settings are read from `$XDG_CONFIG_HOME/herdarchy/herdarchy.toml`, then from `private.toml` in the same directory, whose keys replace those of the first file. Keep environment-specific values such as agent names in `private.toml`.

```toml
[patrol]
leads = ["lead-a"]        # agent names to check; empty means nothing to do
due_token = "due"         # pane metadata token that holds the due time
confirm_passes = 2        # passes in a row before a stalled Lead is notified

[notify]
title = "herdarchy"       # title of the herdr notification
queue_command = ""        # if set, run `<cmd> add --kind <kind> --from herdarchy -- <text>` instead
```

### State

Patrol keeps its episodes in the patrol state file, `$XDG_STATE_HOME/herdarchy/patrol.json`. Each pass holds an exclusive lock on `patrol.lock` beside it and replaces the file by atomic rename; a pass that waits for another pass's lock stops on an interrupt. A state file that cannot be parsed, or that lacks the `episodes` list or a field a pass always writes, stops the pass with exit status 1 and is left untouched.

### Exit status

| Code | Meaning |
| --- | --- |
| 0 | done, or no Leads configured |
| 1 | bad arguments, bad config, unreadable state file, the report could not be written, or SIGINT or SIGTERM while waiting for another pass's lock |
| 75 | herdr could not be read, or a notification failed; run again later |

`--help` and argument errors write no files. Help (`help`, `-h` or `--help`) prints to standard output and exits 0, also when other words that are not flags follow it: asking for help is not an error. See the command line conventions in `docs/design.md`.

## License

[Apache License 2.0](LICENSE)
