# herdarchy

[![CI](https://github.com/herdarchy-dev/herdarchy/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/herdarchy-dev/herdarchy/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/github/go-mod/go-version/herdarchy-dev/herdarchy)](go.mod)
[![License](https://img.shields.io/github/license/herdarchy-dev/herdarchy)](LICENSE)

_Herd your herds._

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

- `herdarchy store init` / `herdarchy status` — initializes and inspects the local SQLite store.
- `herdarchy worker spawn` / `list` / `collect` and `herdarchy cleanup` — enforces the Meta -> Lead -> Worker hierarchy, isolates implementation workers in Git worktrees, and cleans up orphaned roles safely.
- `herdarchy mail send` / `forward` / `reply` / `close` / `hook` / `sync-remotes` — carries asks, replies, and notes across Claude Code, Codex, and Antigravity (`agy`) agents (locally and over SSH), with bundled [Claude Code](docs/mail.md#enable-the-plugin), [Codex, and Antigravity](docs/mail.md#codex-and-antigravity---host-codex----host-agy) plugins.
- `herdarchy mail sweep` and `herdarchy patrol` — writes unhandled mail, Lead/blocked-agent checks, and cross-host infra/quota stops (`--remotes`) to Inbox feed files.
- `herdarchy handoff prepare` / `stage` / `commit` / `abort` / `status` — transactional Meta rotation and Lead engine switching.
- `herdarchy service install` / `uninstall` / `status` — manages the macOS LaunchAgent for periodic mail sweeps and patrol.

## Install

Requires Go (see `go.mod`) and `herdr` on `PATH` (macOS / Linux).

```sh
git clone https://github.com/herdarchy-dev/herdarchy
cd herdarchy
make build                      # writes bin/herdarchy
bin/herdarchy --help
bin/herdarchy patrol --dry-run
```

### Prebuilt releases

GitHub releases include static binaries for macOS and Linux on `arm64` and `amd64`, plus `checksums.txt`. Verify the checksum manifest's build provenance with:

```sh
gh attestation verify checksums.txt --repo herdarchy-dev/herdarchy
```

### Herdr plugin

Install the Herdr plugin for automatic tab labels and workspace sorting:

```sh
herdr plugin install herdarchy-dev/herdarchy/plugins/herdr
```

For a local clone, link the plugin with `herdr plugin link ./plugins/herdr`.

## Docs

- [Commands](docs/commands.md) — full command tree and quick reference
- [Design](docs/design.md) — architecture, roles, and design decisions
- [Store](docs/store.md) — local store setup and `status`
- [Mail](docs/mail.md) — messaging, hooks, SSH relay, and `mail sweep`
- [Patrol](docs/patrol.md) — Lead checks, blocked-agent reporting, and scheduling
- [Agent Skill](skills/herdarchy/SKILL.md) — operational guide for agents

## License

[Apache License 2.0](LICENSE)
