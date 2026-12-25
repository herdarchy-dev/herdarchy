---
title: herdarchy
layout: hextra-home
---

{{< hextra/hero-headline >}}
Run your coding agents as one team
{{< /hextra/hero-headline >}}

<div class="hx:mt-6 hx:mb-8">
{{< hextra/hero-subtitle >}}
Herdarchy coordinates Claude Code, Codex, and Antigravity agents in [herdr](https://github.com/herdrdev/herdr) panes. Agents make the judgment calls while Herdarchy enforces the role hierarchy, mail delivery, independent reviews, and workspace cleanup between them.
{{< /hextra/hero-subtitle >}}
</div>

<div class="hx:flex hx:flex-wrap hx:gap-4 hx:mb-12">
{{< hero-button icon="play" text="Getting Started" link="docs/getting-started/" >}}
{{< secondary-button icon="book-open" text="Guides" link="docs/guides/" >}}
{{< secondary-button icon="terminal" text="CLI Reference" link="docs/reference/cli/" >}}
{{< secondary-button icon="github" text="GitHub" link="https://github.com/herdarchy-dev/herdarchy" >}}
</div>

{{< hextra/hero-section >}}How it fits together{{< /hextra/hero-section >}}

You talk directly to Meta, which delegates each project to a Lead, and each Lead delegates scoped tasks to Workers. Agent hooks invoke the `herdarchy` CLI to track roles, route mail, and enforce gates in a local SQLite store.

<div class="hx:w-full hx:mb-12">

```mermaid
flowchart LR
    you(["You"]) <--> meta["Meta"]
    subgraph panes ["Agents in herdr panes"]
        meta -->|ask| leadA["Lead"]
        meta -->|ask| leadB["Lead"]
        leadA -->|ask| w1["Worker"]
        leadA -->|ask| w2["Worker"]
        leadB -->|ask| w3["Worker"]
    end
    panes <-->|hooks| cli["herdarchy CLI"]
    cli <--> store[("Local store")]
```

</div>

{{< hextra/feature-grid >}}
{{< hextra/feature-card icon="mail" title="Mail that gets answered" subtitle="Hooks deliver each ask to the right pane and file the reply automatically. A scheduled sweep surfaces asks that no agent is acting on." link="docs/guides/mail/" >}}
{{< hextra/feature-card icon="shield-check" title="Proof before done" subtitle="Evidence, independent reviews, and approvals bind to the exact commit, and gates refuse completion or merges without them." link="docs/guides/gates-and-evidence/" >}}
{{< hextra/feature-card icon="switch-horizontal" title="Handoffs without lost work" subtitle="Rotate Meta into a fresh session or move a Lead to another agent engine while keeping its children and open asks intact." link="docs/guides/handoffs/" >}}
{{< hextra/feature-card icon="eye" title="Patrol for stalled agents" subtitle="A single pass detects blocked panes, expired sign-ins, quota stops, and unreachable remote hosts." link="docs/guides/patrol/" >}}
{{< hextra/feature-card icon="server" title="Multiple machines" subtitle="Relay mail and patrol findings across remote Herdr hosts over SSH without running a daemon on remote machines." link="docs/guides/multiple-machines/" >}}
{{< hextra/feature-card icon="puzzle" title="Plugins for three agents" subtitle="Hook plugins for Claude Code, Codex, and Antigravity, plus a Herdr plugin for tab labels and workspace order." link="docs/guides/plugins-and-hooks/" >}}
{{< /hextra/feature-grid >}}
