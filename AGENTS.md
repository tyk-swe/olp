## Agent skills

Skills live in `.agents/skills/` as the canonical copy, with `.claude/skills/` and `.devin/skills/` symlinking to it, and Codex, OpenCode and Muse Code reading `.agents/skills/` directly. Update lockfile skills with `npx skills@latest update`. `sol-loop` and `babysit-pr` are local forks of `t3dotgg/tstack` without lockfile entries (adding `@codex review` PR fallback, `chatgpt-codex-connector` support, and defaulting `pr-wait` to `--until green` because this repo has no review bots), so refresh them by hand from upstream and keep the local changes. Do not also install the Claude Code or Codex plugin for these skills, or every skill will appear twice in that harness

Use the `cdx-workers` skill (`.agents/skills/cdx-workers/SKILL.md`) by default for non-trivial implementation once the spec or plan is settled, skipping it when already running inside a worker (`CODEX_WORKER=1`)
