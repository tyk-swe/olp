import { formProblem, normalizeDecimal, type Validation } from '#lib/editing/validation.js';
import type { CreateRouteDraftInput, ReplaceRouteDraftInput } from '#lib/features/routes/api.js';
import { emptyBehavior, type RouteBehavior } from './routeBehavior.js';
import { validateRouteEditor, type RouteEditorValues } from './routeEditor.js';
import { canonicalHeaderName } from './routePassthrough.js';
import { providerModel, type EditableTarget, type RouteModelOption } from './routeTargetModel.js';

function attemptSettings(values: RouteEditorValues) {
  return {
    overall_timeout_ms: values.overallTimeoutMs ?? 0,
    max_attempts: values.maxAttempts ?? (values.behavior?.passthrough ? 1 : 0)
  };
}

function normalizeBudget(budget: RouteBehavior['budget']): RouteBehavior['budget'] {
  if (!budget) return budget;
  return {
    ...budget,
    daily_cost_limit: budget.daily_cost_limit ? normalizeDecimal(budget.daily_cost_limit) : budget.daily_cost_limit,
    monthly_cost_limit: budget.monthly_cost_limit
      ? normalizeDecimal(budget.monthly_cost_limit)
      : budget.monthly_cost_limit
  };
}

function behaviorFields(behavior: RouteBehavior | undefined) {
  const value = behavior ?? emptyBehavior();
  return {
    fallbacks: value.fallbacks.map((item) => ({ ...item, route: item.route.trim() })),
    selectors: value.selectors,
    retry: value.retry,
    affinity: value.affinity,
    budget: normalizeBudget(value.budget),
    cache: value.cache,
    prompt_cache: value.prompt_cache,
    tool_execution: value.tool_execution,
    toolsets: value.toolsets,
    responses_mcp_items: value.responses_mcp_items,
    run_limits: value.run_limits,
    passthrough: value.passthrough
      ? { ...value.passthrough, headers: (value.passthrough.headers ?? []).map(canonicalHeaderName) }
      : null,
    ...(value.caller_cost_exempt !== undefined ? { caller_cost_exempt: value.caller_cost_exempt } : {}),
    ...(value.provider_fetched_documents !== undefined
      ? { provider_fetched_documents: value.provider_fetched_documents }
      : {}),
    ...(value.max_body_bytes !== undefined ? { max_body_bytes: value.max_body_bytes } : {})
  };
}

function targetFields(target: EditableTarget) {
  return {
    priority: target.priority,
    weight: target.weight ?? 0,
    timeout_ms: target.timeoutMs ?? 0,
    tags: target.tags ?? [],
    shadow: target.shadowSampleRate == null ? null : { sample_rate: target.shadowSampleRate }
  };
}

function routeFields(values: RouteEditorValues) {
  return {
    slug: values.slug.trim(),
    operations: values.operations,
    ...attemptSettings(values),
    fidelity: values.fidelity,
    ...behaviorFields(values.behavior)
  };
}

export function validateCreateRoute(
  values: RouteEditorValues,
  modelOptions: RouteModelOption[]
): Validation<CreateRouteDraftInput, 'targets'> {
  const issue = validateRouteEditor(values);
  if (issue) return formProblem(issue);
  const targets = values.targets.flatMap((target) => {
    const model = providerModel(target, modelOptions);
    return model
      ? [{ provider_id: model.providerId, provider_model: model.upstreamModel, ...targetFields(target) }]
      : [];
  });
  if (targets.length !== values.targets.length) {
    return { ok: false, fieldErrors: { targets: 'Choose an available provider model for each target.' } };
  }
  return { ok: true, value: { ...routeFields(values), project_id: values.projectId || null, targets } };
}

export function validateReplaceRoute(values: RouteEditorValues): Validation<ReplaceRouteDraftInput, 'targets'> {
  const issue = validateRouteEditor(values);
  if (issue) return formProblem(issue);
  const targets = values.targets.map((target) => ({
    provider_model_id: target.providerModelId,
    ...targetFields(target)
  }));
  return { ok: true, value: { ...routeFields(values), targets } };
}
