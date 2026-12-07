---
name: swe-workers
description: >-
  Delegate decision-free implementation, test writing, and mechanical build or
  lint fix loops to free SWE-2.1 workers via the Devin CLI (sequentially or in
  parallel). Use proactively for substantial settled execution work that saves
  frontier tokens or wall-clock time without sacrificing quality. Never use for
  exploration, searching, auditing, or finding bugs or tech debt. Skip when
  judgment or design is needed, delegation overhead beats doing it directly, or
  already inside a worker (DEVIN_WORKER=1).
---

# SWE Workers

Use local `devin` CLI sessions on free SWE-2.1 models strictly as execution
workers, keeping discovery, investigation, design, planning, and final
verification on the frontier model.

## Recursion guard

Never invoke `devin` or activate this skill if `DEVIN_WORKER=1` is set in the
environment or if you are already running on an `swe-2-1` model. Always pass
`DEVIN_WORKER=1` when launching a worker, and tell every worker not to call
`devin` or spawn sub-agents.

## When to delegate vs do it directly

Delegate only when every design, naming, contract, and edge-case decision is
settled, all relevant files and symbols are identified, and delegating saves
frontier tokens or wall-clock time. Good fits are implementing a settled spec or
plan across multiple files (boilerplate, wiring, migrations, repetitive
refactors, porting an existing pattern), writing or updating tests with decided
cases and assertions, and running mechanical build, test, or lint fix loops with
a clear fix rule.

Never delegate codebase exploration, searching, read-only sweeps, audits, or
discovery tasks such as hunting bugs, identifying tech debt, or tracking down an
unknown root cause. Work directly when writing the brief and reviewing the diff
would cost nearly as many frontier tokens as making the change yourself (such as
one- or two-file tweaks), when requirements are ambiguous or need architectural
tradeoffs, or when `devin` is unavailable or unauthenticated.

## Model selection

Default to `--model swe-2-1-high` (free, 262K context window). Flex to other
free tiers when helpful, using `swe-2-1-medium` for trivial mechanical edits and
`swe-2-1-xhigh` or `swe-2-1-max` for larger multi-file specs or longer
mechanical fix loops. Never use paid `-lightning` variants
(`swe-2-1-*-lightning`) unless the user explicitly asks.

## Running headless workers

Pass prompts via piped stdin (`<<'EOF'`) or `--prompt-file <path>`, never as a
string after flags following `-p` (the CLI parser treats it as a path argument
and fails). Always pass `-p`, `DEVIN_WORKER=1`,
`--respect-workspace-trust false`, and `--process-model in-process` (keeps
parallel workers isolated from shared daemon state and clean to terminate). Use
`--verbosity 1` instead of `0` for compact tool progress in logs.

```bash
DEVIN_WORKER=1 devin -p \
  --model swe-2-1-high \
  --permission-mode autonomous \
  --sandbox \
  --process-model in-process \
  --respect-workspace-trust false \
  --verbosity 0 <<'EOF'
<decision-free brief>
EOF
```

If `--sandbox` blocks external caches or binaries (Go build or module caches,
Node package caches, or git worktree metadata outside the workspace), point
caches inside the workspace (such as `GOCACHE` or `TMPDIR`), switch to
`--permission-mode accept-edits` and run tests yourself after exit, or use
`--permission-mode dangerous` when the worker must run trusted local build and
test commands.

## Parallelization and workspace isolation

Split two or more independent slices (separate packages, test suites, migration
targets) across parallel workers via background tasks or shell jobs with
separate log files. Keep concurrency practical for the machine (typically 2 to 5
workers, lower for heavy builds or tests).

By default, run parallel workers in-place with strict, disjoint file ownership,
naming the exact files each worker may modify and forbidding edits outside that
list. Use temporary detached `git worktree` checkouts
(`git worktree add --detach /tmp/swe-worker-<name> HEAD`) only when slices could
touch overlapping files, run conflicting code generators or build outputs (such
as `make api`), or attempt riskier bulk edits. Run `devin` inside the worktree,
inspect `git diff`, apply the clean changes back to the main workspace, and
remove it with `git worktree remove`.

## Writing a decision-free brief

Keep briefs concise, concrete, and self-contained so the worker implements
directly without searching, exploring, or guessing. Include the exact goal,
exact files and locations to read and modify (plus explicit boundaries on files
not to touch), exact signatures, types, behavior, and relevant repo conventions
(such as no unnecessary comments and early returns), whether to run a scoped
verification command and which one, a rule to stop and report any ambiguity or
blocker instead of guessing, a reminder not to invoke `devin` or spawn
sub-agents, and a short report format (modified files, checks run, blockers).

## Verification and failure handling

Let each worker run a fast, scoped check (such as a single Go package or Vitest
file) before returning, or skip per-worker checks and run one combined build and
test pass yourself after parallel workers finish when faster. Always inspect
`git status` and `git diff`.

Fix small slips directly yourself when faster and cheaper than writing another
brief. If a worker goes off-spec on a larger mechanical slice, tighten the brief
to remove the gap and retry at most once. If a slice keeps drifting, it has
hidden decisions and should be finished directly on the frontier model.
