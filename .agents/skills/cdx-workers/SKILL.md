---
name: cdx-workers
description: >-
  Default to delegating non-trivial implementation (features, settled bug fixes,
  refactors, tests, mechanical fix loops) to gpt-6.3-astra medium (fast mode)
  workers via the Codex CLI (codex --yolo). gpt-6.3-astra medium is frontier-grade
  on non-design implementation given a clear, ready-to-implement brief
  regardless of size. Keep standalone exploration, audits, design, root-cause
  debugging, and final verification on the frontier model. Skip for tiny tweaks,
  open design questions, or when CODEX_WORKER=1.
---

# CDX Workers

Delegate non-trivial implementation (features, settled bug fixes, refactors,
tests, and mechanical build or lint fix loops) to local `codex --yolo`
`gpt-6.3-astra` (medium, fast mode) workers by default once the spec or plan is
settled. `gpt-6.3-astra` medium is frontier-grade on non-design implementation
regardless of task size when given a clear, ready-to-implement task, and
produces poor output on open-ended or overly ambitious prompts that leave
product or design calls to the worker.

Keep standalone exploration, audits, design, root-cause debugging, and final
verification on the frontier model. Workers may read surrounding code while
implementing a settled spec. Edit directly only for tiny tweaks where writing
the brief is bigger than the edit, when requirements or design tradeoffs are
still open, or when `codex` is unavailable or unauthenticated.

## Recursion guard

Never invoke `codex` or use this skill if `CODEX_WORKER=1` is set. Always pass
`CODEX_WORKER=1` and tell workers not to invoke `codex` or spawn sub-agents.

## Running workers

Always use `--model gpt-6.3-astra` with `-c model_reasoning_effort=medium`
(always `medium`, never flex reasoning effort up or down) and fast mode
(`-c service_tier=fast`).

Pass prompts via stdin (`<<'EOF'`) to `codex --yolo exec`. Always pass
`CODEX_WORKER=1`, `--yolo`, `exec`, `--model gpt-6.3-astra`,
`-c model_reasoning_effort=medium`, `-c service_tier=fast`, and `-o <out-file>`
with stdout/stderr redirected to a log file so only the final summary enters
parent context (saving tokens; inspect the log only on failure).

```bash
out=/tmp/cdx-worker-<name>.out
log=/tmp/cdx-worker-<name>.log
CODEX_WORKER=1 codex --yolo exec \
  --model gpt-6.3-astra \
  -c model_reasoning_effort=medium \
  -c service_tier=fast \
  -o "$out" >"$log" 2>&1 <<'EOF'
<ready-to-implement brief>
EOF
status=$?
cat "$out" 2>/dev/null || tail -n 60 "$log"
exit $status
```

## Briefs

Do the thinking up front and give a concise, concrete, ready-to-implement brief
covering the goal, architecture constraints, acceptance criteria, key
entrypoints or target files (plus strict write boundaries for parallel
workers), relevant repo conventions, optional scoped check command, a rule to
stop on design ambiguity or blockers instead of guessing, a rule not to add
tests unless explicitly requested, the no-`codex`/no-sub-agents rule, and a
short report format (files changed, checks run, blockers). Let `gpt-6.3-astra`
handle internal structure and minor local naming or edge-case details.

## Parallelization and verification

Run 2 to 5 independent slices concurrently via background tasks or shell jobs
with separate logs (fewer for heavy builds). Run in-place by default with
strict, disjoint file ownership. Use detached `git worktree` checkouts
(`git worktree add --detach /tmp/cdx-worker-<name> HEAD`) only for overlapping
files, conflicting generators (`make api`), or riskier bulk edits, then inspect
`git diff`, apply back, and `git worktree remove`.

Let each worker run a fast scoped check or run one combined build and test pass
yourself afterward. Always inspect `git status` and `git diff`, and remove
unrequested tests that `gpt-6.3-astra` adds on its own (it tends to add extra
low-value tests, so strip most or all of them unless explicitly ordered). Fix
small slips directly, retry a larger off-spec slice at most once with a tighter
brief, and finish on the frontier model if hidden decisions keep surfacing.
