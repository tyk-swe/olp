---
name: sol-loop
description: Review a change with one independent reviewer when the user asks for a sol loop or full-send calls for it.
---

# sol-loop

Use GPT-6.3 Astra (`gpt-6.3-astra`) at `medium` reasoning effort for each
review round unless the user specifies another model or effort. Keep the
same reviewer across rounds when the harness supports it.

Check each finding against the code and the intended behavior. Make the
smallest fix that addresses a real problem and push back on scope creep.

## Budget

- Default: 3 rounds total. Round 1 is full. Later rounds check only
  changed code and open findings.
- Extend to 5 only for security, permissions, auth, data loss, or
  state/concurrency, while a blocker or should stays open with evidence. Or when
  the user asks.
- Stop early if a round returns only nits. Declined nits, comment/doc/format-only
  fixes, and deleting or trimming low-value tests need no new round.
- Use one reviewer. It must not start subagents or other reviewers.
- Keep a ledger: id, severity, outcome, usage if returned. Never guess it.

## 1. Scope

Run `git status --short`. Do not stash, discard, or include unrelated
changes. Limit review to the change paths if they separate cleanly.
Otherwise stop and ask.

Find the base after `git fetch origin`:

- PR: `gh pr view <n> --json baseRefName,headRefOid`. Check out the branch
  only if clean. Confirm `HEAD` is the PR head, or ahead only by this
  change. Base: `git merge-base HEAD origin/<baseRefName>`.
- Local: `git merge-base HEAD origin/<default-branch>`. No remote: a base
  the user names, or `HEAD` for uncommitted changes only.

The change is base to working tree in those paths, with untracked files.
Use one diff command all rounds. State intent and out-of-scope in 1-2
sentences. Run covering checks. Do not send code this change breaks. Note
missing or pre-failing checks in the brief.

## 2. Start the reviewer

Check the harness for the selected model and effort. Use their exact values
when delegating. If the user specified either setting and a route cannot
honor it, skip that route. Report a blocker if no route can honor the
request. Never attribute an unverified review to the selected model.

In T3, call `orchestrator_capabilities`. Use `delegate_task` every round
(`role: "review"`, `mode: "async"`). Save `taskId`. Use a new
`clientRequestId` per round. `childThreadId` is for storage. Do not use
`t3_thread_send`, `create_threads`, or `t3_thread_launch` for review.

If T3 tools are not listed, try one direct capability call. Outside T3,
use a native subagent and save its ID. In Codex, check `list_agent_models`
and set both `model` and `reasoning_effort` on `spawn_agent` with
`fork_turns: "none"`. Send the full brief below. In Claude Code, use a
custom subagent only if it supports the selected model and effort.

If direct delegation is unavailable, try these fallbacks in order.

Fallback 1 (local Codex CLI). If `codex` is installed and authenticated
locally, pipe the round brief to a read-only non-interactive review. Use
the selected model and effort in place of the defaults below when overridden.

`codex exec -s read-only -m gpt-6.3-astra -c model_reasoning_effort="medium" -`

Record the model and effort reported by `codex`. Local `codex exec` reviews
the working tree directly, so do not commit or push during the loop. If the
CLI is unavailable or fails, use Fallback 2 only when the user has left
model and effort selection to the skill.

Fallback 2 (`@codex review` on GitHub via `chatgpt-codex-connector`):

- Commit the scoped changes (keep unrelated working-tree changes out) and push
  the branch. This fallback is the one exception to "Do not push during the
  loop" in section 5.
- Check for an existing PR on the branch (`gh pr view --json number,url,headRefOid,isDraft`).
  If no PR exists yet, open a draft PR (`gh pr create --draft`) so `file-pr`
  (or the user) can finalize the description and mark it ready later.
- Check whether `chatgpt-codex-connector` already completed or is actively
  reviewing the pushed `HEAD` SHA (`codex-review-state:v1` /
  `codex-review-receipt:v1`). If not, post `@codex review` verbatim with
  `gh pr comment <n> --body "@codex review"`. Do not add the
  `leaving-pr-comments` banner to this trigger comment.
- Wait only for Codex to finish on `HEAD` (not full CI): run `babysit-pr`'s
  `scripts/pr-wait <n> --until reviewed --timeout 600` (using its absolute
  path), or in T3 Code use `watch_pull_request` and verify
  `chatgpt-codex-connector` completed on `HEAD` (call `unwatch_pull_request`
  before stopping).
- If `chatgpt-codex-connector` times out, errors, or is unavailable on the
  repo, report the blocker. Do not substitute another model and never treat
  timeout or silence as approval.

Do not edit scoped files while review runs. Wait for the notice. Do not
poll or start a second reviewer. Timeout, error, or no reply is not
approval. On failure, cancel, verify stop, restart with the ledger.

Round 1 brief (T3 children get no history):

```
Review only. Do not edit, commit, push, comment on PRs, or start subagents.
Repo: <abs path> Base: <sha> Intent: <intent> Out of scope: <scope> Checks: <results>
See: git diff <base> [-- <paths>]; git status --short (read untracked).
Read surrounding code. Find bugs, broken callers, mismatch with intent.
Skip style unless it hides a bug. Hold to the smallest change. Flag code,
guards, or low-value/redundant tests the intent does not need (name the fix:
delete, trim, or fold). Do not ask for permanent tests on rare cases, UI
polish, or nits; ask for a test only when you name the realistic future
regression and why existing checks miss it. Other paths, rare cases, small
perf, extra compat: nits.
blocker = intended case wrong. should = real bug callers will hit, in intent. nit = rest.
Reply:
VERDICT: APPROVE or CHANGES
S1 [blocker|should|nit] <file>:<line> <claim>. Fix: <suggestion> (stable ids)
```

## 3. Answer findings

Check each finding and severity yourself. Another path, rare case, small
cost, or a bare "add a test" ask that does not clear the repo's testing bar
is a nit, whatever label it came with.

- Agree: smallest fix. Prefer delete or narrow over new lock, cache,
  helper, or option. Fix the case that happened and prove the fix (repro,
  throwaway test, or runtime check). Commit a permanent test only if it
  clears the repo's testing bar; delete throwaway repro tests after
  verifying. Never add tests to satisfy a nit or optional suggestion.
- Disagree: say why, with evidence (file:line, test, output).
- Out of scope or nit: decline in one line. List as follow-up.

Update the ledger. Re-run checks and `git diff --shortstat <base>`. If
review grew the diff, cut first. Do not agree just to end the loop.

In the `@codex review` PR fallback, treat Codex's inline review threads on
`HEAD` as findings and a completed review with no unresolved findings (or a
receipt reporting no major issues) as `APPROVE`. For each handled inline
thread, reply with the fix or written reason using `leaving-pr-comments`, then
resolve the thread after the reply posts.

## 4. Next round

Start one only if budget remains and a blocker or should is open, behavior code
changed, or approval does not cover the current behavior diff. Use a fresh
`delegate_task` in T3, a fresh run of the Fallback 1 command
with the same model and effort, or follow up the saved native ID. Send the round 1 brief,
the ledger (`fixed:` / `disagree:` / `declined:` + evidence), the same base
diff, and the change since last round. Limit the reviewer to open ids and changed code.
Mark each old id `resolved` or `still open: <reason>`.

In the `@codex review` PR fallback, commit the fixes, push the branch, post
`@codex review` verbatim as a top-level PR comment, and wait for Codex on the
new `HEAD` with `pr-wait <n> --until reviewed --timeout 600` (same 3-round
default / 5-round extended budget).

## 5. Stop and ship

Agreed: APPROVE on the current behavior diff, no blocker or should open,
no concern of your own. Stuck: an item stays disputed after two replies,
or budget ends. Show both sides in 2-3 lines each. The user decides.
Budget end is not approval.

Do not push during the loop (except when using the `@codex review` PR fallback,
which pushes each round for Codex to review). Push after agreement only if the
user asked to push, ship, or update the PR. If you push to a PR, add above the
model blurb:

`Reviewed with sol-loop: <N> rounds with <model>. Verdict: approved`.

Add `on <effort>` only if verified. For the `@codex review` PR fallback, use
`@codex review` as `<model>` and omit effort.

Report: rounds, model, what changed after review, diff size before/after, fixed and
declined findings with reasons, usage if exposed (else say not), pushed or not.
