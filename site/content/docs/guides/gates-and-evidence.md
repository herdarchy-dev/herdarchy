---
title: Gates and Evidence
description: How evidence, independent reviews and approvals are bound to a commit, and which commands the gates refuse.
weight: 30
prev: docs/guides/mail
next: docs/guides/handoffs
---

An agent's claim that tests passed is not proof. Herdarchy records verifiable proof in the local store, binds each record to an exact commit hash, and refuses gated actions without it. Whenever the commit changes, previous proof no longer counts.

| Record   | Made by              | Needed for                                                          |
| -------- | -------------------- | ------------------------------------------------------------------- |
| Evidence | `herdarchy evidence` | `DONE` from an implementation Worker; a merge ask                   |
| Review   | `herdarchy review`   | A push to a public repository; a merge                              |
| Approval | `herdarchy decision` | A merge; a configured protected action; a push over the line budget |

## Evidence

Record verifiable check results for the current commit with `herdarchy evidence`. The `evidence run` subcommand executes a command and stores its pass or fail outcome for HEAD, `evidence pr` records live GitHub pull request check statuses, and `evidence list` displays stored records; [`evidence deploy`](/docs/reference/cli/evidence/deploy/) and [`evidence render`](/docs/reference/cli/evidence/render/) cover deployment and visual checks:

```sh
herdarchy evidence run -- make test
herdarchy evidence pr 42
herdarchy evidence list
```

A Worker spawned with `--implementation` cannot end its turn with `DONE` until its current HEAD has passing evidence. When a change has no runnable check, record an explicit waiver explaining why:

```sh
herdarchy evidence waiver --reason "Comment-only change"
```

## Independent review

Run `herdarchy review` to launch a fresh, read-only reviewer agent and inspect its stored verdict with `herdarchy review check`. The packet includes the diff, acceptance criteria, HEAD evidence and, by default, findings from the latest review on this branch. Use `--include-prior=false` to omit those findings. The reviewer never sees the implementation conversation and returns `ACCEPT` or `REJECT`:

```sh
herdarchy review --pr 42 --pr-body body.md
herdarchy review check
```

After three consecutive `REJECT` verdicts on the same repository branch, every caller must stop, including Meta and standalone shells. If you have a parent, end your turn with `QUESTION:` describing the recurring findings and another approach. A new ask or reply from that parent after the latest rejection lets an active role retry. A note does not count. The workflow's `max_rework` limit still applies.

Without that direction, obtain explicit user approval after the latest rejection. From the reviewed checkout, record it for this branch and HEAD using a fresh decision key:

```sh
herdarchy decision record --key retry-42 --kind approval \
  --repo "$(git rev-parse --path-format=absolute --git-common-dir)" \
  --operation "review-retry:$(git branch --show-current)" --head "$(git rev-parse HEAD)" approved
```

Keep these rules in mind when running or configuring independent reviews:

- For a tracked Worker, the acceptance criteria come from its open ask, and the Worker cannot replace them. In other sessions, supply `--criteria` or `--criteria-text`.
- Block only on concrete defects, information leaks, unjustified test weakening or materially false claims. Cleanup suggestions and speculative hardening are advisory. With prior findings, check only their resolution and regressions introduced by the fixes.
- An `ACCEPT` verdict carries across a rebase only when `git range-diff` confirms that the commits themselves did not change.
- Passing `--pr-body` binds the pull request body text to the review, so a different body is refused when creating a pull request on a public repository.
- Antigravity is the default reviewer backend. Override it per run with `--backend`, or permanently by setting `default_backend` in the `[review]` table of `private.toml`.
- Set `[review].require_different_family = true` (false by default) in `private.toml` to refuse reviews by a family that implemented the change. Herdarchy combines `agent_kind` from active roles whose resolved worktree matches the reviewed worktree (or the caller Worker if none owns it) with exact-address `Co-authored-by` trailers from the target merge base to HEAD: `noreply@openai.com` identifies `codex`, `noreply@anthropic.com` identifies `claude`, and `noreply@google.com` or `antigravity@google.com` identifies `agy`. A subdirectory or symlink to the same worktree matches. If neither source identifies a family, or the local role store or Git range is unreadable, review is refused. A commit without a trailer is allowed when another source identifies a family. A false or missing trailer is caught only while the implementing role is active. `agy` remains one family regardless of model. When enabled, `review check`, pre-push, public PR creation and merge gates, and merge `decision ask` recheck stored reviews against the current HEAD families. Carry-over reviews use the current target merge base, and unknown reviewer backends are refused. Set `[review].profile_order = ["profile-a", "profile-b"]` to choose a named profile automatically when neither `--backend` nor `--profile` is given. Set `require_explicit = true` in an individual `[review.profiles.<name>]` to exclude it from automatic selection while retaining explicit `--profile` use. With cross-family review enabled, Herdarchy skips profiles from implementer families; otherwise it uses the first listed profile that is neither explicit-only nor paused. Active cooldowns skip automatic selection; usage-limit failures add a 30-minute cooldown before review advances. Explicit `--profile` runs while paused and prints a stderr note. Names must exist in `[review.profiles]` and may not repeat. If every listed profile is excluded or paused, review is refused with guidance to resume a profile, add an eligible entry, or pass `--profile`; other failures and explicit flags stop fallback.

### Derived workflow stages

Roles with `workflow = "impl-review"` must record passing `evidence run` or a waiver before review, then reach an `ACCEPT` review before filing `DONE`. Roles with `workflow = "impl-review-pr"` also need passing PR checks and an answered, non-denied merge approval before `DONE`. These stages are derived from records for the current HEAD, so a new commit returns the role to implementation automatically. Roles with no workflow keep the existing gates.

Spawn a Worker with `herdarchy worker spawn --workflow impl-review` or `--workflow impl-review-pr`; `--max-rework` overrides the default of three REJECT reviews. Use `herdarchy tree show` to view each role's derived stage and rework count. Reaching the limit blocks further review and sends a deduplicated waking note to the parent role.

## Decisions and approvals

Use `herdarchy decision` to request, record, and verify human approvals bound to the current commit:

```sh
herdarchy decision ask --key owner/repo:pr-42:merge --kind approval --operation merge "Merge PR 42?"
herdarchy decision record --key owner/repo:pr-42:merge "approved"
herdarchy decision check --key owner/repo:pr-42:merge
```

The `decision ask` command refuses a key that already has an answer unless you pass `--supersede` with a reason. For a merge operation, `decision ask` also requires passing `evidence pr` and an `ACCEPT` review on HEAD. Any recorded approval applies strictly to that exact commit hash.

## Prerequisites

When an ask, task, or decision has [prerequisites](/docs/guides/mail/), evidence, reviews, and decisions also record which upstream outcomes they saw. Use repeatable `herdarchy decision ask --after REF` to bind decision prerequisites, `herdarchy dep check REF` to verify current status, and `herdarchy dep list --stale` to find changed providers. `DONE`, a Worker's `review check` and push, and `herdarchy decision` are refused with `dep_unsatisfied` while a prerequisite is unsatisfied, and with `dep_stale` after it changed. Evidence can be recorded while a prerequisite is pending; record it again once the prerequisite is satisfied.

## The command gate

The agent plugins invoke [`gate bash`](/docs/reference/cli/gate/bash/) before every shell command. When a command is blocked, it never executes and the agent receives the sanctioned replacement:

| Refused                                                                                                                                    | Use instead                                                            |
| ------------------------------------------------------------------------------------------------------------------------------------------ | ---------------------------------------------------------------------- |
| Foreground `sleep` calls totaling at least 60 seconds for Meta and Lead roles | Wait for a Herdarchy notification or schedule a timer |
| Overriding `XDG_CONFIG_HOME` or `XDG_STATE_HOME` for `herdarchy`, including through shell wrappers | Use the configured policy and state directories |
| Starting an agent with `herdr agent start`                                                                                                 | `herdarchy worker spawn`                                               |
| Starting `claude`, `codex`, or `agy` with `herdr pane run` (including through `sh -c`, `env`, or similar wrappers); other `herdr pane run` commands remain allowed | `herdarchy worker spawn`, or `herdarchy review` for a read-only review |
| `git worktree add`                                                                                                                         | `herdarchy worker spawn --implementation`                              |
| `git worktree remove` under managed roots                                                                                                  | `herdarchy worker collect` or `herdarchy cleanup --apply`                |
| `herdr tab rename` and `herdr tab set-title`                                                                                               | Nothing; the hooks manage tab labels                                   |
| Skipping Git hooks, for example with `--no-verify` or `core.hooksPath`                                                                     | Fix what the hook reports                                              |
| `gh pr merge` without `--match-head-commit`, an approval, and an `ACCEPT` review for HEAD                                                  | `herdarchy decision` and `herdarchy review`                            |
| Pull request, issue, release, or commit text that fails the lint rules                                                                     | Correct the text; check it with `herdarchy gate text`                  |

`git worktree remove` is allowed only for an existing absolute target that resolves outside managed roots; relative or unresolved targets are refused.

The worktree removal guard does not inspect commands embedded in `sh -c` or `eval`, other wrapper programs, aliases, script files, or command names or subcommands assembled at runtime.

By default, `[hierarchy] mode` is set to `"warn"`. Setting `mode = "enforce"` in the `[hierarchy]` table also causes the command gate to refuse direct `herdr` commands that create, rename, or move tabs, workspaces, and agents, requiring `herdarchy tab create`, `role rename`, and `role move` instead. It also refuses `git commit`, `push`, `cherry-pick`, `revert`, and `am` from a Lead, which hands the change to an implementation Worker with `herdarchy worker spawn --implementation`.

## The push gate

Install [`gate pre-push`](/docs/reference/cli/gate/pre-push/) in a Git `pre-push` hook to guard pushes initiated by agents while letting your own manual pushes proceed. The push gate refuses a push in four cases:

1. a push to the default branch;
2. commits in which `gitleaks` finds a secret;
3. changes that exceed the added-line budget in `[worker] diff_budget` or `[lint] max_diff_lines`, unless a `large_diff` approval exists for HEAD;
4. a push to a public repository without an `ACCEPT` review. In the `[review]` table, `private_repo_rules` and `public_repo_rules` classify repositories; the more specific match wins, and both ties and unmatched repositories count as public.

Configure `.git/hooks/pre-push` with the script below so Git passes the pushed refs to the gate on standard input:

```sh
#!/bin/sh
exec herdarchy gate pre-push "$@"
```
