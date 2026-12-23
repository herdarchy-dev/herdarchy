---
title: Getting Started
weight: 1
---

## Prerequisites

Use the Go version declared in the repository's `go.mod` and install [herdr](https://github.com/herdrdev/herdr) for agent terminal management.

## Install

```sh
git clone https://github.com/herdarchy-dev/herdarchy
cd herdarchy
make build
```

The executable is written to `bin/herdarchy`. Add it to your `PATH`, or run it from that location.

## Initialize and continue

Run `bin/herdarchy store init` to create local state. Continue with the [store guide](/docs/guides/store/), [mail guide](/docs/guides/mail/), [patrol guide](/docs/guides/patrol/), and [CLI reference](/docs/reference/cli/).
