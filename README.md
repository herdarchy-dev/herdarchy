# herdarchy

*Herd your herds.*

Herdarchy coordinates coding agents running in [herdr](https://github.com/herdrdev/herdr) panes as one team: a **Meta** that you talk to, a **Task Lead** for each project, and **Workers** that do the work. Agents make the judgment calls, Herdarchy enforces the deterministic checks and mail between them, and herdr owns the terminals and agent processes.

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

- **Meta** oversees every project, talks to you, and delegates asks to Task Leads.
- **Task Lead** plans one project, delegates to Workers, checks their results, and publishes a `due` time while waiting.
- **Worker** executes a scoped task and ends its turn with `DONE`, `BLOCKED`, or `QUESTION`.

Mail between roles is kept in a local SQLite store and delivered by hooks rather than typed into input boxes; `patrol` and `mail sweep` report stalled Leads, blocked agents, and unhandled mail.

## What works now

- `herdarchy patrol` — checks configured Leads (stalled, invalid `due`, or past `due`) and any `blocked` agent on this machine.
- `herdarchy store init` / `herdarchy status` — initializes and inspects the local SQLite store.
- `herdarchy mail send` / `close` / `hook` — carries asks, replies, and notes between Claude Code agents via the bundled [Claude Code plugin](docs/mail.md#enable-the-plugin).
- `herdarchy mail sweep` — writes unhandled mail to an Inbox feed file (`--remotes` also mirrors enabled remote herdr hosts over SSH).
- `herdarchy service install` / `uninstall` / `status` — manages the macOS LaunchAgent for periodic mail sweeps.

## Install

Requires Go (see `go.mod`) and `herdr` on `PATH` (macOS / Linux).

```sh
git clone https://github.com/herdarchy-dev/herdarchy
cd herdarchy
make build                      # writes bin/herdarchy
bin/herdarchy --help
bin/herdarchy patrol --dry-run
```

## Docs

- [Design](docs/design.md) — architecture, roles, and open design questions
- [Patrol](docs/patrol.md) — Lead checks, blocked-agent reporting, and scheduling
- [Store](docs/store.md) — local store setup and `status`
- [Mail](docs/mail.md) — `mail send`/`close`, Claude Code plugin hooks, and `mail sweep`

## License

[Apache License 2.0](LICENSE)
