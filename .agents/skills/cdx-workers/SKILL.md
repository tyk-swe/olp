---
name: cdx-workers
description: >-
  Default to delegating non-trivial coding work (features, bug fixes, refactors,
  tests, fix loops, bounded debugging) to gpt-6.3-astra (medium, fast mode)
  workers via codex --yolo. Astra is semi-frontier and works best with a clear
  goal and outcome rather than micromanagement. Keep major design or product
  calls, high-stakes audits, and final verification on the frontier model. Skip
  for tiny edits or when CODEX_WORKER=1.
---

# CDX Workers

Delegate non-trivial work (features, bug fixes, refactors, tests, build or lint
fix loops, and bounded debugging) to local `codex --yolo` `gpt-6.3-astra`
workers by default. `gpt-6.3-astra` is semi-frontier and handles end-to-end
implementation, codebase exploration, and local design decisions well when given
a clear goal. Keep major product or architecture tradeoffs, broad audits, and
final verification on the frontier model, and edit directly for tiny tweaks or
when `codex` is unavailable.

## Prompting

Do not micromanage workers. Give each worker only a clear goal and expected
outcome, and let `gpt-6.3-astra` decide how to get there. Avoid step-by-step
plans, file-by-file instructions, or implementation checklists. Add only hard
constraints that define the outcome itself, plus disjoint write boundaries when
running workers in parallel and a reminder not to invoke `codex` or spawn
sub-agents.

## Running workers

Never invoke `codex` or use this skill if `CODEX_WORKER=1` is set. Default to
`gpt-6.3-astra` with `medium` reasoning and `fast` tier, piping the prompt over
stdin and redirecting output to a log so only the final summary enters context.

```bash
out=/tmp/cdx-worker-<name>.out
log=/tmp/cdx-worker-<name>.log
CODEX_WORKER=1 codex --yolo exec \
  --model gpt-6.3-astra \
  -c model_reasoning_effort=medium \
  -c service_tier=fast \
  -o "$out" >"$log" 2>&1 <<'EOF'
<clear goal and expected outcome>
EOF
status=$?
cat "$out" 2>/dev/null || tail -n 60 "$log"
exit $status
```

## Parallelization and review

Run independent tasks concurrently with separate logs, either in-place with
disjoint write ownership or in detached `git worktree` checkouts
(`git worktree add --detach /tmp/cdx-worker-<name> HEAD`) when edits or
generators like `make api` could collide. Always review `git status` and
`git diff`, run final verification, and trim any unrequested low-value tests
Astra adds on its own.
