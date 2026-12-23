---
title: herdarchy
---

Coordinate coding agents as a team. Herdarchy enforces task handoffs, mail, reviews, and safe cleanup while [herdr](https://github.com/herdrdev/herdr) manages agent terminals.

## Architecture

```mermaid
flowchart LR
    User --> Meta --> Lead --> Worker
    Worker --> Herdarchy[Herdarchy CLI]
    Herdarchy --> Herdr
```

## Explore

- [Getting Started](/docs/getting-started)
- [Guides](/docs/guides/)
- [CLI Reference](/docs/reference/cli/)
