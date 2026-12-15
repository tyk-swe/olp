import { isAmount } from '#lib/editing/formats.js';
import { formProblem, normalizeDecimal, type Validation } from '#lib/editing/validation.js';
import { validRouteSlug } from '#lib/routeIdentity.js';
import type { components } from '#lib/management/schema.js';
import type { RouteBehavior } from './routeBehavior.js';
import { validatePassthroughConfig } from './routePassthrough.js';
import { providerModel, type EditableTarget, type RouteModelOption } from './routeTargetModel.js';

export type RouteEditorValues = {
  slug: string;
  operations: string[];
  overallTimeoutMs?: number;
  maxAttempts?: number;
  targets: EditableTarget[];
  projectId?: string;
  fidelity: components['schemas']['RouteFidelity'];
  behavior?: RouteBehavior;
  selectorsError?: string | null;
};

export function routeValidation(
  values: RouteEditorValues,
  inventory?: RouteModelOption[]
): Validation<RouteEditorValues, 'targets'> {
  const issue = validateRouteEditor(values);
  if (issue) return formProblem(issue);
  if (inventory && values.targets.some((target) => !providerModel(target, inventory))) {
    return { ok: false, fieldErrors: { targets: 'Choose an available provider model for each target.' } };
  }
  return { ok: true, value: values };
}

export function validateRouteEditor(values: RouteEditorValues): string | null {
  if (!validRouteSlug(values.slug)) {
    return 'Use 1–256 letters, digits, slashes, dots, underscores, colons, @, or hyphens, starting with a letter or digit.';
  }
  if (!values.operations.length) return 'Select at least one supported operation.';
  if (!values.targets.length) return 'Add at least one eligible provider model target.';
  if (
    values.maxAttempts != null &&
    (!Number.isInteger(values.maxAttempts) || values.maxAttempts < 1 || values.maxAttempts > 32767)
  )
    return 'Maximum attempts must be between 1 and 32767.';
  if (
    values.overallTimeoutMs != null &&
    (!Number.isInteger(values.overallTimeoutMs) || values.overallTimeoutMs < 1 || values.overallTimeoutMs > 3600000)
  )
    return 'Overall deadline must be between 1 and 3600000 ms.';
  for (const [index, target] of values.targets.entries()) {
    if (!target.providerModelId) return `Choose a provider model for target ${index + 1}.`;
    if (!Number.isInteger(target.priority) || target.priority < 0 || target.priority > 32767)
      return 'Enter a priority between 0 and 32767 for target ' + (index + 1) + '.';
    if (target.weight != null && (!Number.isInteger(target.weight) || target.weight < 1 || target.weight > 1000000))
      return 'Enter a weight between 1 and 1000000 for target ' + (index + 1) + '.';
    if (
      target.timeoutMs != null &&
      (!Number.isInteger(target.timeoutMs) ||
        target.timeoutMs < 1 ||
        (values.overallTimeoutMs != null && target.timeoutMs > values.overallTimeoutMs))
    )
      return 'Enter a positive timeout within the overall deadline for target ' + (index + 1) + '.';
  }
  return validateTargetRoles(values.targets) ?? validateRouteBehavior(values);
}

export function validateTargetRoles(targets: EditableTarget[]): string | null {
  for (const target of targets) {
    const rate = target.shadowSampleRate;
    if (rate != null && !(rate > 0 && rate <= 1))
      return 'A shadow target mirrors a share of requests greater than 0 and at most 1.';
  }
  if (targets.length && targets.every((target) => target.shadowSampleRate != null))
    return 'Declare at least one target that serves callers rather than shadowing them.';
  return null;
}

export function validateRouteBehavior(values: RouteEditorValues): string | null {
  if (values.selectorsError) return values.selectorsError;
  const behavior = values.behavior;
  if (!behavior) return null;
  return (
    validateToolExecution(behavior, values.fidelity) ??
    validatePassthroughRoute(values, behavior) ??
    validateFallbacks(behavior.fallbacks, values.slug) ??
    validateSelectors(behavior.selectors, values.targets) ??
    validateRetry(behavior.retry) ??
    validateAffinity(behavior.affinity) ??
    validateCaching(behavior, values.fidelity) ??
    validateBodyLimit(behavior.max_body_bytes) ??
    validateSpendCap(behavior.budget)
  );
}

function validateToolExecution(behavior: RouteBehavior, fidelity: RouteEditorValues['fidelity']): string | null {
  if (behavior.tool_execution === 'gateway' && fidelity.mode !== 'transformed')
    return 'Gateway tool execution requires a transformed route.';
  return null;
}

function validatePassthroughRoute(values: RouteEditorValues, behavior: RouteBehavior): string | null {
  const bindingProblem = validatePassthroughConfig(behavior.passthrough);
  if (bindingProblem) return bindingProblem;
  if (!behavior.passthrough)
    return values.operations.includes('passthrough')
      ? 'The passthrough operation requires a pass-through binding.'
      : null;
  if (values.operations.length !== 1 || values.operations[0] !== 'passthrough')
    return 'A pass-through route serves only the passthrough operation.';
  if (values.targets.length !== 1 || values.targets[0]?.shadowSampleRate != null)
    return 'A pass-through route binds exactly one serving connection without mirroring.';
  if (values.maxAttempts != null && values.maxAttempts !== 1) return 'A pass-through route makes exactly one attempt.';
  if (values.fidelity.mode === 'transformed') return 'A pass-through route cannot declare translation.';
  if (
    behavior.fallbacks.length ||
    behavior.selectors.length ||
    Object.keys(behavior.retry).length ||
    behavior.affinity ||
    behavior.cache ||
    behavior.prompt_cache
  )
    return 'A pass-through route cannot use fallback, selectors, retry, affinity or response caching.';
  return null;
}

function validateFallbacks(fallbacks: RouteBehavior['fallbacks'], slug: string): string | null {
  if (fallbacks.length > 4) return 'Declare at most 4 fallback routes.';
  const trimmedSlug = slug.trim();
  for (const fallback of fallbacks) {
    const target = fallback.route.trim();
    if (!validRouteSlug(target) || target === trimmedSlug) return 'Every fallback names another route by its slug.';
    if (!fallback.on.length) return `Fallback “${target}” needs at least one condition.`;
  }
  return null;
}

function validateSelectors(selectors: RouteBehavior['selectors'], targets: EditableTarget[]): string | null {
  const serving = new Set(
    targets.filter((target) => target.shadowSampleRate == null).flatMap((target) => target.tags ?? [])
  );
  for (const selector of selectors) {
    if (!selector.route && !selector.tags?.length)
      return `Selector “${selector.id}” needs target tags or a route to delegate to.`;
    const missing = selector.tags?.find((tag) => !serving.has(tag));
    if (missing) return `Selector “${selector.id}” names tag “${missing}”, which no serving target carries.`;
  }
  return null;
}

function validateRetry(retry: RouteBehavior['retry']): string | null {
  for (const [kind, rule] of Object.entries(retry)) {
    if (
      !rule ||
      rule.max_retries < 0 ||
      rule.max_retries > 10 ||
      rule.base_backoff_ms < 0 ||
      rule.max_backoff_ms < rule.base_backoff_ms ||
      rule.max_backoff_ms > 60000
    )
      return `The ${kind} retry rule needs 0–10 retries and a backoff no longer than 60000 ms.`;
  }
  return null;
}

function validateAffinity(affinity: RouteBehavior['affinity']): string | null {
  if (affinity?.source === 'label' && !affinity.label?.trim())
    return 'Session affinity by label names an attribution label.';
  return null;
}

function validateCaching(
  { cache, prompt_cache }: RouteBehavior,
  fidelity: RouteEditorValues['fidelity']
): string | null {
  if (fidelity.mode === 'strict' && (cache?.mode === 'semantic' || prompt_cache))
    return 'Semantic caching and prompt-cache insertion require a transformed route.';
  if (cache?.mode === 'semantic' && (!cache.embedding_route || !cache.allow_unsealed_vectors))
    return 'Semantic caching requires an embedding route and the unencrypted-vector acknowledgement.';
  return null;
}

function validateBodyLimit(cap: RouteBehavior['max_body_bytes']): string | null {
  if (cap != null && (!Number.isSafeInteger(cap) || cap < 1 || cap > 1073741824))
    return 'Use a body limit from 1 to 1073741824 bytes, or leave it empty.';
  return null;
}

function validateSpendCap(budget: RouteBehavior['budget']): string | null {
  if (!budget) return null;
  const limits = [budget.daily_cost_limit, budget.monthly_cost_limit].map((limit) =>
    limit ? normalizeDecimal(limit) : ''
  );
  if (limits.every((limit) => !limit)) return 'A route spend cap declares a daily or monthly limit.';
  if (limits.some((limit) => limit && !isAmount(limit)))
    return 'Spend caps are decimal amounts with up to 12 decimal places.';
  return null;
}
