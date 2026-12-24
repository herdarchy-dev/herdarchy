---
title: herdarchy
layout: hextra-home
---

{{< hextra/hero-headline >}}
Run your coding agents as one team
{{< /hextra/hero-headline >}}

<div class="hx:mt-6 hx:mb-8">
{{< hextra/hero-subtitle >}}
Herdarchy coordinates Claude Code, Codex and Antigravity agents in [herdr](https://github.com/herdrdev/herdr) panes. Agents make the judgment calls; Herdarchy enforces the hierarchy, mail, reviews and cleanup between them.
{{< /hextra/hero-subtitle >}}
</div>

<div class="hx:flex hx:flex-wrap hx:gap-4 hx:mb-12">
{{< hextra/hero-button text="Getting Started" link="docs/getting-started/" >}}
{{< hextra/hero-button text="Guides" link="docs/guides/" style="background:transparent;color:inherit;box-shadow:inset 0 0 0 1px currentColor" >}}
{{< hextra/hero-button text="CLI Reference" link="docs/reference/cli/" style="background:transparent;color:inherit;box-shadow:inset 0 0 0 1px currentColor" >}}
{{< hextra/hero-button text="GitHub" link="https://github.com/herdarchy-dev/herdarchy" style="background:transparent;color:inherit;box-shadow:inset 0 0 0 1px currentColor" >}}
</div>

{{< hextra/hero-section >}}How it fits together{{< /hextra/hero-section >}}

You talk to Meta. Meta hands each project to a Lead, and the Lead hands scoped tasks to Workers.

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
{{< hextra/feature-card icon="mail" title="Mail that gets answered" subtitle="Hooks deliver each ask and file the reply. A sweep reports the asks that no agent is acting on." link="docs/guides/mail/" >}}
{{< hextra/feature-card icon="shield-check" title="Proof before done" subtitle="Evidence, reviews and approvals are bound to the exact commit, and gates refuse the action without them." link="docs/guides/gates-and-evidence/" >}}
{{< hextra/feature-card icon="switch-horizontal" title="Handoffs without lost work" subtitle="Rotate Meta or move a Lead to another agent engine while its open asks stay in place." link="docs/guides/handoffs/" >}}
{{< hextra/feature-card icon="eye" title="Patrol for stalled agents" subtitle="One pass finds blocked agents, expired sign-ins, quota stops and unreachable hosts." link="docs/guides/patrol/" >}}
{{< hextra/feature-card icon="server" title="Several machines" subtitle="Relay mail and patrol findings over SSH. Remote hosts run no daemon." link="docs/guides/multiple-machines/" >}}
{{< hextra/feature-card icon="puzzle" title="Plugins for three agents" subtitle="Hook plugins for Claude Code, Codex and Antigravity, plus a Herdr plugin for tab labels and workspace order." link="docs/guides/plugins-and-hooks/" >}}
{{< /hextra/feature-grid >}}
