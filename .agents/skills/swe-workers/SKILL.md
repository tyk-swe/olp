---
name: swe-workers
description: >-
  Delegate well-specified, decision-free implementation, test writing, mechanical
  build or lint fix loops, and heavy read-only codebase sweeps to free SWE-2.1
  worker agents via the Devin CLI (sequentially or in parallel). Proactively use
  when a task has substantial grunt work with settled decisions and delegating
  saves frontier tokens or wall-clock time without sacrificing quality. Skip when
  judgment or design is needed, when delegation overhead beats doing the work
  directly, or when already running inside a worker (DEVIN_WORKER=1).
---

# SWE Workers

Use local `devin` CLI sessions running free SWE-2.1 models as execution workers
while keeping all design, architecture, planning, and final verification on the
frontier orchestrator model. SWE-2.1 is strong at carrying out concrete,
decision-free specs and weak at open-ended design or judgment calls.

## Recursion guard

Never invoke `devin` or activate this skill if `DEVIN_WORKER=1` is set in the
environment, or if you are already running on an `swe-2-1` model. Always pass
`DEVIN_WORKER=1` when launching a worker, and tell every worker not to call
`devin` or spawn sub-agents.

## When to delegate vs do it directly

Delegate only when every design, naming, contract, and edge-case decision is
already settled, and delegating saves frontier tokens or wall-clock time.

Good fits for SWE-2.1 workers include implementing a settled spec or plan across
multiple files (boilerplate, wiring, migrations, repetitive refactors, porting an
existing pattern), writing or updating tests when the exact cases and assertions
are decided, running mechanical build, test, or lint fix loops where the fix rule
is clear, and heavy read-only sweeps across many files or logs against a concrete
checklist.

Do the work directly instead when writing the brief and reviewing the diff would
cost nearly as many frontier tokens as making the change yourself (such as small
one- or two-file tweaks), when requirements are ambiguous or require architectural
tradeoffs, when debugging an unknown root cause, or when `devin` is unavailable
or unauthenticated.

## Model selection

Default to `--model swe-2-1-high`, which is free with a 262K context window. You
may flex across the other free SWE-2.1 tiers when it helps, using `swe-2-1-medium`
for simple read-only sweeps or trivial mechanical edits, and `swe-2-1-xhigh` or
`swe-2-1-max` for larger multi-file specs or longer mechanical fix loops.

Never use paid `-lightning` variants (`swe-2-1-*-lightning`) unless the user
explicitly asks for them.

## Running headless workers

Always run workers non-interactively with `-p`, `DEVIN_WORKER=1`,
`--process-model in-process` (keeps parallel workers isolated from shared daemon
state and clean to terminate), `--respect-workspace-trust false`, and
`--verbosity 0` (use `1` if you want compact tool progress in logs).

Pass prompts via piped stdin (`<<'EOF'`) or `--prompt-file <path>`. Do not put a
prompt string after flags following `-p`, because the CLI parser treats it as a
path argument and fails.

Match `--permission-mode` to the task.

Read-only sweep or inventory worker:

```bash
DEVIN_WORKER=1 devin -p \
  --model swe-2-1-high \
  --permission-mode normal \
  --process-model in-process \
  --respect-workspace-trust false \
  --verbosity 0 <<'EOF'
<decision-free brief>
EOF
```

Editing and verification worker:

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

If `--sandbox` blocks external tool caches or binaries (such as Go build or module
caches, Node package caches, or git worktree metadata outside the workspace),
either point caches inside the workspace (for example `GOCACHE` or `TMPDIR`),
switch to `--permission-mode accept-edits` and run tests yourself after the
worker exits, or use `--permission-mode dangerous` when the worker must execute
trusted local build and test commands.

## Parallelization and workspace isolation

Split work across parallel workers whenever there are two or more independent
slices, such as separate packages, test suites, migration targets, or read-only
audit shards. Launch workers concurrently via background tasks or shell jobs with
separate log files, keeping concurrency practical for the machine (typically 2 to
5 workers, lower when workers run heavy builds or tests).

Prefer hybrid isolation based on whether slices can collide.

By default, run parallel workers in-place in the current working tree with strict,
disjoint file ownership. Name the exact files each worker may modify and forbid
touching anything outside that list. This avoids merge overhead and is fastest.

Use temporary `git worktree` checkouts only when workers could touch overlapping
files, run conflicting code generators or build outputs (such as `make api`), or
attempt riskier bulk edits. Create each worktree detached from `HEAD` (for
example `git worktree add --detach /tmp/swe-worker-<name> HEAD`), run `devin`
inside that directory, inspect `git diff`, apply the clean changes back to the
main workspace, and remove the temporary worktree with `git worktree remove`.

## Writing a decision-free brief

Keep briefs concise, concrete, and self-contained so the worker does not waste
turns exploring or guessing. Include the exact goal, the exact files to read and
modify (plus explicit boundaries on files not to touch), exact signatures, types,
behavior, and repository conventions that matter for the edit (for example no
unnecessary comments and early returns), whether the worker should run a scoped
verification command and which command to run, a rule to stop and report any
ambiguity or blocker instead of guessing, a reminder not to invoke `devin` or
spawn sub-agents, and a short report format (modified files, checks run, and any
blockers).

## Verification and failure handling

Stay flexible on verification and recovery while always keeping final ownership
on the frontier model.

You can let each worker run a fast, scoped check (such as a single Go package or
Vitest file) before returning, or skip per-worker checks and run one combined
build and test pass yourself after parallel workers finish when that is faster.
Always inspect `git status` and `git diff` for edits, and spot-check concrete
claims in read-only reports before acting on them.

If a worker makes a small slip, fix it directly yourself whenever that is faster
and cheaper than writing another brief. If a worker goes off-spec on a larger
mechanical slice, tighten the brief to remove the gap and retry at most once. Do
not enter repeated retry loops. If a slice keeps drifting, it contains hidden
decisions and should be finished directly on the frontier model.
