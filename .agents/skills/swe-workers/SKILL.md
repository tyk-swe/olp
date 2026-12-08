---
name: swe-workers
description: >-
  Default to delegating non-trivial implementation (features, settled bug fixes,
  refactors, tests, mechanical fix loops) to free SWE-2.1 workers via the Devin
  CLI. SWE-2.1 is frontier-grade on non-design implementation given a clear,
  ready-to-implement brief regardless of size. Keep standalone exploration,
  audits, design, root-cause debugging, and final verification on the frontier
  model. Skip for tiny tweaks, open design questions, or when DEVIN_WORKER=1.
---

# SWE Workers

Delegate non-trivial implementation (features, settled bug fixes, refactors,
tests, and mechanical build or lint fix loops) to free local `devin` SWE-2.1
workers by default once the spec or plan is settled. SWE-2.1 is frontier-grade
on non-design implementation regardless of task size when given a clear,
ready-to-implement task, and produces poor output on open-ended or overly
ambitious prompts that leave product or design calls to the worker.

Keep standalone exploration, audits, design, root-cause debugging, and final
verification on the frontier model. Workers may read surrounding code while
implementing a settled spec. Edit directly only for tiny tweaks where writing
the brief is bigger than the edit, when requirements or design tradeoffs are
still open, or when `devin` is unavailable or unauthenticated.

## Recursion guard

Never invoke `devin` or use this skill if `DEVIN_WORKER=1` is set or you are
running on an `swe-2-1` model. Always pass `DEVIN_WORKER=1` and tell workers
not to invoke `devin` or spawn sub-agents.

## Running workers

Default to `--model swe-2-1-xhigh` (free, 262K context). Flex down to
`swe-2-1-high` or `swe-2-1-medium` for simple work and up to `swe-2-1-max` for
the largest implementations. Never use paid `-lightning` variants unless asked.

Pass prompts via stdin (`<<'EOF'`) or `--prompt-file <path>`, never as a
trailing string after `-p` flags. Always pass `-p`, `DEVIN_WORKER=1`,
`--respect-workspace-trust false`, and `--process-model in-process`. Use
`--verbosity 1` for compact tool logs.

```bash
DEVIN_WORKER=1 devin -p \
  --model swe-2-1-xhigh \
  --permission-mode autonomous \
  --sandbox \
  --process-model in-process \
  --respect-workspace-trust false \
  --verbosity 0 <<'EOF'
<ready-to-implement brief>
EOF
```

If `--sandbox` blocks caches or binaries (Go or Node caches, external worktree
metadata), point caches inside the workspace (`GOCACHE`, `TMPDIR`), use
`--permission-mode accept-edits` and run checks yourself, or use
`--permission-mode dangerous` for trusted local build and test runs.

## Briefs

Do the thinking up front and give a concise, concrete, ready-to-implement brief
covering the goal, architecture constraints, acceptance criteria, key
entrypoints or target files (plus strict write boundaries for parallel
workers), relevant repo conventions, optional scoped check command, a rule to
stop on design ambiguity or blockers instead of guessing, the
no-`devin`/no-sub-agents rule, and a short report format (files changed, checks
run, blockers). Let SWE-2.1 handle internal structure and minor local naming or
edge-case details.

## Parallelization and verification

Run 2 to 5 independent slices concurrently via background tasks or shell jobs
with separate logs (fewer for heavy builds). Run in-place by default with
strict, disjoint file ownership. Use detached `git worktree` checkouts
(`git worktree add --detach /tmp/swe-worker-<name> HEAD`) only for overlapping
files, conflicting generators (`make api`), or riskier bulk edits, then inspect
`git diff`, apply back, and `git worktree remove`.

Let each worker run a fast scoped check or run one combined build and test pass
yourself afterward. Always inspect `git status` and `git diff`. Fix small slips
directly, retry a larger off-spec slice at most once with a tighter brief, and
finish on the frontier model if hidden decisions keep surfacing.
