# herdarchy

*Herd your herds.*

Herdarchy coordinates coding agents that run in [herdr](https://github.com/herdrdev/herdr) panes as one team: a Meta that you talk to, a Task Lead for each project, and the Workers that do the work. The agents make the judgment calls, Herdarchy runs the deterministic checks between them, and herdr owns the terminals and the agent processes: **LLM decides. Herdarchy enforces. herdr executes.**

## The team

```mermaid
flowchart TD
    you(["You"])
    subgraph panes [Agents in herdr panes]
        meta["Meta"]
        leadA["Task Lead"]
        leadB["Task Lead"]
        w1["Worker"]
        w2["Worker"]
        w3["Worker"]
    end
    you ---|talk| meta
    meta -->|ask| leadA
    meta -->|ask| leadB
    leadA -->|ask| w1
    leadA -->|ask| w2
    leadB -->|ask| w3
```

Meta, the Leads and the Workers are agents in herdr panes. Herdarchy knows each agent only by its herdr agent name: the agent named `meta` is Meta, and patrol checks the agents that its config lists as Leads, and any agent that is blocked. An ask hands work to another agent, usually one level down, and the answer goes back to the agent that asked. The mail between them is kept in a SQLite store on the machine.

The duties below follow the [design](docs/design.md). Of the limits, Herdarchy enforces only those on mail so far.

### Meta

- **Does:** oversees every project, relays messages word for word, handles what patrol reports, and owns the task tree.
- **May not:** give the final approval for scope changes, merges, config changes, deletions or paid jobs, which stays with you. It does not take over a thread that you start with a Lead directly.
- **Talks:** sends asks to the Leads. It is the agent named `meta`, and the parent of every agent that holds no open ask. It is shown all its mail at once and files no verdict at the end of its turns.

### Task Lead

- **Does:** plans one project, splits it into tasks, delegates them to Workers, collects and checks the results, and arranges an independent review.
- **May not:** give those final approvals either, or close an ask it was sent instead of answering it.
- **Talks:** answers the ask it was given and sends asks to its Workers. While it waits for something, it publishes a `due` time on its pane. Patrol reports a Lead that is idle or done with no `due`, that is blocked, or whose `due` has passed.

### Worker

- **Does:** researches, implements, tests or drafts in its own environment.
- **May not:** write to GitHub before approval, or close the ask it was given instead of answering it.
- **Talks:** ends the turn that was shown an ask with a verdict, as below.

### How they talk

Claude Code hooks deliver each agent's mail and file the last message of a turn that was shown an ask. The word that starts the message's last line, or else its first line, decides what happens to it. With `DONE`, it answers the ask. With `BLOCKED` or `QUESTION`, it goes back to the agent that asked as an ask of its own, once per ask. With none of these words, it goes back as a note.

The first time a turn ends that way on an ask, the note wakes nobody, and the Stop hook blocks the end of the turn once to ask for one of these words, or, if it may block that turn no more, puts the ask back as unread. After that, the note wakes the agent that asked, and the ask stays open.

An idle agent is woken when an ask or a reply arrives for it. After you press Esc in an agent's turn, the mail it has not read no longer wakes it, until one of its turns ends normally or a new session of it starts, but for one wake when its waiter reaches its limit, 23 hours by default; mail sent after the Esc still does. An agent sends an ask or a note with `herdarchy mail send`, and only the sender of an ask can withdraw it, with `herdarchy mail close`.

## Status

What works now:

- `herdarchy patrol` checks the Leads on this machine that its config names, and notifies you of a Lead that is stalled or past its `due`, and of any agent on this machine that is blocked.
- `herdarchy store init` creates the local store, and `herdarchy status` reads it.
- `herdarchy mail send`, `herdarchy mail close` and the `herdarchy mail hook` steps carry asks, replies and notes between Claude Code agents on one machine. The hooks come as a Claude Code plugin in this repository: [enable it](docs/mail.md#enable-the-plugin).
- `herdarchy mail sweep` finds the mail that no agent acts on and writes it to an Inbox feed file.

Not yet:

- Nothing in this repository runs `patrol` or `mail sweep` on a schedule. Each run is one pass.
- Inbox does not show the sweep's rows yet, so no person sees that mail yet.
- No command records Leads, Workers or tasks yet.
- Herdarchy starts no agents. You start each agent in herdr and name it there.
- The mail hooks work with Claude Code only.

## Install

You need Go (the version in `go.mod`) to build, and `herdr` on `PATH` to run. Herdarchy runs on macOS and Linux. To repair a store that another program left out of WAL mode, you also need the `sqlite3` command-line shell; the error names the command to run.

```sh
git clone https://github.com/herdarchy-dev/herdarchy
cd herdarchy
make build                      # writes bin/herdarchy
bin/herdarchy --help            # lists the commands
bin/herdarchy patrol --dry-run  # with no Leads configured, says where to list them
```

The last two commands exit 0.

## Read next

- [Design](docs/design.md): purpose, roles, layers and the open design questions.
- [Patrol](docs/patrol.md): what patrol reports, its config, and how a Lead publishes its `due`.
- [Store](docs/store.md): setting up the local store and reading it.
- [Mail](docs/mail.md): sending and closing mail, the Claude Code hooks, and the sweep.

`herdarchy COMMAND --help` summarizes each command.

## Development

`make check` runs the checks that CI runs: gofmt, go vet and `go test -race`. CI runs it on Linux only; on a Mac, `make signoff` runs it for the pushed head of the current branch and, when it passes, records the `signoff/local` commit status with the [gh-signoff](https://github.com/basecamp/gh-signoff) extension of `gh`.

## License

[Apache License 2.0](LICENSE)
