---
title: Gates and Evidence
description: How evidence, independent reviews and approvals are bound to a commit, and which commands the gates refuse.
weight: 30
prev: docs/guides/mail
next: docs/guides/handoffs
---

An agent's report that tests pass is not proof. Herdarchy records proof in the store, binds it to the exact commit, and refuses certain actions without it. When the commit changes, the proof no longer counts.

| Record   | Made by              | Needed for                                                          |
| -------- | -------------------- | ------------------------------------------------------------------- |
| Evidence | `herdarchy evidence` | `DONE` from an implementation Worker; a merge ask                   |
| Review   | `herdarchy review`   | A push to a public repository; a merge                              |
| Approval | `herdarchy decision` | A merge; a configured protected action; a push over the line budget |

## Evidence

```sh
herdarchy evidence run -- make test
herdarchy evidence pr 42
herdarchy evidence list
```

`evidence run` runs the command and records its result for the current HEAD. `evidence pr` checks the live GitHub checks of a pull request. There are also [`evidence deploy`](/docs/reference/cli/evidence/deploy/) and [`evidence render`](/docs/reference/cli/evidence/render/).

A Worker spawned with `--implementation` cannot end a turn with `DONE` until its HEAD has passing evidence. When a change has nothing to run, record why:

```sh
herdarchy evidence waiver --reason "Comment-only change"
```

## Independent review

```sh
herdarchy review --pr 42 --pr-body body.md
herdarchy review check
```

`review` starts a new agent that can only read the repository. It gets the diff, the acceptance criteria and the evidence for HEAD, but no history of the work. It returns `ACCEPT` or `REJECT`.

- For a tracked Worker, the criteria are the text of its open ask, and the Worker cannot replace them. In other sessions, pass `--criteria` or `--criteria-text`.
- The standing criteria treat material copy-pasted logic or configuration, and unsubstantiated or redundant configuration bloat, as blockers. Pure style preferences and minor nits are advisory.
- An `ACCEPT` carries over a rebase only when `git range-diff` shows that the commits did not change.
- `--pr-body` also binds the pull request text, so that a different text is refused when the pull request is created on a public repository.
- The default reviewer is Antigravity. Pass `--backend`, or set `default_backend` in the `[review]` table of `private.toml`.

## Decisions and approvals

```sh
herdarchy decision ask --key owner/repo:pr-42:merge --kind approval --operation merge "Merge PR 42?"
herdarchy decision record --key owner/repo:pr-42:merge "approved"
herdarchy decision check --key owner/repo:pr-42:merge
```

`decision ask` refuses a question that already has an answer, unless you pass `--supersede` with a reason. It refuses a merge ask until HEAD has passing `evidence pr` and an `ACCEPT` review. The recorded approval holds for that HEAD only.

## The command gate

The agent plugins run [`gate bash`](/docs/reference/cli/gate/bash/) before each shell command. A refused command does not run, and the agent is told what to do instead.

| Refused                                                                                                     | Use instead                                                            |
| ----------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------- |
| Starting an agent with `herdr agent start`                                                                  | `herdarchy worker spawn`                                               |
| Starting `claude`, `codex` or `agy` with `herdr pane run`, also through `sh -c`, `env` or a similar wrapper | `herdarchy worker spawn`, or `herdarchy review` for a read-only review |
| `git worktree add`                                                                                          | `herdarchy worker spawn --implementation`                              |
| `herdr tab rename` and `herdr tab set-title`                                                                | Nothing; the hooks manage tab labels                                   |
| Skipping Git hooks, for example with `--no-verify` or `core.hooksPath`                                      | Fix what the hook reports                                              |
| `gh pr merge` without `--match-head-commit`, an approval and an `ACCEPT` review for HEAD                    | `herdarchy decision` and `herdarchy review`                            |
| Pull request, issue, release or commit text that fails the lint rules                                       | Correct the text; check it with `herdarchy gate text`                  |

With `mode = "enforce"` in the `[hierarchy]` table, the gate also refuses direct `herdr` commands that create, rename or move tabs, workspaces and agents. Use `herdarchy tab create`, `role rename` and `role move`. The default mode is `warn`.

`herdr pane run` remains available for other commands; the gate refuses it when it would launch an agent.

## The push gate

[`gate pre-push`](/docs/reference/cli/gate/pre-push/) is meant to run from a Git `pre-push` hook. It checks pushes that an agent makes and lets your own through. It refuses:

1. a push to the default branch;
2. commits in which gitleaks finds a secret;
3. more added lines than the budget in `[worker] diff_budget` or `[lint] max_diff_lines`, unless a `large_diff` approval exists for HEAD;
4. a push to a public repository without an `ACCEPT` review. In the `[review]` table, `private_repo_rules` and `public_repo_rules` classify repositories. The more specific match wins, and a tie counts as public. So does a repository that no rule matches.

A `pre-push` hook that calls the gate can be this short. Git passes the pushed refs on standard input:

```sh
#!/bin/sh
exec herdarchy gate pre-push "$@"
```
