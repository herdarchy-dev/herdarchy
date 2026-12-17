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

See [docs/patrol.md](docs/patrol.md).

## License

[Apache License 2.0](LICENSE)
