# Workspace Loops and Insight Triage

Define ongoing workspace loops and triage the resulting insights.

## Workspace Loops

A loop defines an ongoing **objective** for Stitch to work against:
- List workspace loops: `stitch find loops --json`
- List starter templates: `stitch create loop --templates`
- Create from a template: `stitch create loop --template ui-prototyping --json`
- Create with a custom objective: `stitch create loop --objective="Evaluate visual rhythm and interactive surfaces across application routes (/feed, /schedule) to transform passive readouts into tactile direct-manipulation surfaces. Ground solutions in the 1280px desktop grid and primary reference screen with zero decorative clutter." --json`

Use the `loop` or `loops` resource name (`goal` is the wire name and fails with `VALIDATION_ERROR` on creation). Pass `--template <id>` or `--objective` (with optional `--description`) so creation runs non-interactively without waiting on stdin. Each registry template (such as `ui-prototyping` — *Scale Interactive Visual Prototyping*) declares its objective. Workspace skills use server-side defaults.

### Defining Effective Objectives

Write durable, outcome-focused objectives that continue evaluating new material as the codebase evolves, rather than single closed tasks that finish after one pass:
- Prefer `"Evaluate visual rhythm across application routes to ensure mobile schedule views are glanceable and tactile"` over `"Fix table spacing"`.
- Prefer `"Transform booking readouts into direct-manipulation surfaces across /venues and /checkout"` over `"Add a map to /venues"`.
- Prefer `"Bring archive views up to standard of live views with authentic materiality"` over `"Add pagination to /results"`.

## Insights and Triage

Insight generation runs asynchronously on the server and typically takes 15 minutes or longer without live CLI streaming. Once complete, inspect findings with `stitch find insights --json`, `stitch get insight <id> --json`, or `stitch api workspaces/{id}/insights`:
- State how many insights are pending triage and their priority distribution (`P1`, `P2`).
- Present top insights with clear titles, routes, and payoff explanations to guide solution selection.
