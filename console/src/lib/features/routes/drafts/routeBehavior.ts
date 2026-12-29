import type { components } from '#lib/management/schema.js';
import type { RETRY_CLASSES } from '#lib/management/enums.js';
import { isJsonObject, parseJson } from '#lib/editing/json.js';

export type RouteBehavior = components['schemas']['RouteBehavior'];
export type RouteSelector = components['schemas']['RouteSelector'];
export type FallbackCondition = components['schemas']['FallbackCondition'];
export type RetryClass = (typeof RETRY_CLASSES)[number];

const fallbackLabels: Record<FallbackCondition, string> = {
  exhausted: 'Every attempt failed',
  context_window: 'Context window exceeded',
  content_filter: 'Content filter refusal',
  rate_limit: 'Rate limited',
  budget: 'Spend cap exhausted',
  guardrail_blocked: 'Guardrail blocked'
};
export const fallbackConditions = Object.entries(fallbackLabels) as [FallbackCondition, string][];

const retryLabels: Record<RetryClass, string> = {
  connect: 'Connection failures',
  timeout: 'Timeouts',
  rate_limit: 'Rate limits',
  upstream_server: 'Upstream server errors',
  guardrail_blocked: 'Guardrail blocks'
};
export const retryClasses = Object.entries(retryLabels) as [RetryClass, string][];

export function emptyBehavior(): RouteBehavior {
  return {
    fallbacks: [],
    selectors: [],
    retry: {},
    affinity: null,
    budget: null,
    passthrough: null,
    certification: 'certified',
    tool_execution: '',
    toolsets: [],
    responses_mcp_items: false
  };
}

export function parseSelectors(text: string): RouteSelector[] | string {
  if (!text.trim()) return [];
  const parsed = parseJson(text);
  if (!parsed.ok || !Array.isArray(parsed.value)) return 'Selectors must be a JSON array of selector objects.';
  for (let index = 0; index < parsed.value.length; index += 1) {
    const problem = selectorProblem(parsed.value[index], index);
    if (problem) return problem;
  }
  return parsed.value.map(normalizeSelector);
}

function isStringArray(value: unknown): value is string[] {
  return Array.isArray(value) && value.every((item) => typeof item === 'string');
}

function selectorProblem(value: unknown, index: number): string | null {
  const label = `Selector ${index + 1}`;
  if (!isJsonObject(value)) return `${label} must be a JSON object.`;
  if (typeof value.id !== 'string' || !value.id.trim()) return `${label} needs a non-empty string id.`;
  if (!isJsonObject(value.when)) return `${label} needs a when object.`;
  if (value.route != null && typeof value.route !== 'string') return `${label} route must be a string.`;
  if (value.tags != null && !isStringArray(value.tags)) return `${label} tags must be an array of strings.`;
  const extraKey = Object.keys(value).find((key) => !['id', 'when', 'route', 'tags'].includes(key));
  if (extraKey) return `${label} has unsupported field "${extraKey}".`;
  for (const [key, field] of Object.entries(value.when)) {
    switch (key) {
      case 'operations':
      case 'modalities':
      case 'reasoning_effort':
        if (field !== null && !isStringArray(field)) return `${label} when.${key} must be an array of strings.`;
        break;
      case 'min_input_tokens':
      case 'max_input_tokens':
      case 'min_output_tokens':
      case 'max_output_tokens':
        if (field !== null && !Number.isSafeInteger(field)) return `${label} when.${key} must be an integer.`;
        break;
      case 'streaming':
      case 'tools':
      case 'structured_output':
        if (field !== null && typeof field !== 'boolean') return `${label} when.${key} must be a boolean.`;
        break;
      case 'attribution':
        if (
          field !== null &&
          (!isJsonObject(field) ||
            Object.entries(field).some(
              ([attrKey, attrValues]) => !attrKey.trim() || !isStringArray(attrValues) || attrValues.length === 0
            ))
        )
          return `${label} when.attribution must map label names to non-empty arrays of strings.`;
        break;
      case 'classifier':
        if (
          field !== null &&
          (!isJsonObject(field) ||
            typeof field.route !== 'string' ||
            !isStringArray(field.labels) ||
            typeof field.timeout_ms !== 'number' ||
            !Number.isSafeInteger(field.timeout_ms) ||
            field.timeout_ms < 1 ||
            field.timeout_ms > 30000 ||
            (field.min_score != null &&
              (typeof field.min_score !== 'number' ||
                Number.isNaN(field.min_score) ||
                field.min_score < 0 ||
                field.min_score > 1)) ||
            Object.keys(field).some((name) => !['route', 'labels', 'timeout_ms', 'min_score'].includes(name)))
        )
          return `${label} when.classifier must specify route, labels, and timeout_ms (1 to 30000).`;
        break;
      case 'plugin':
        if (
          field !== null &&
          (!isJsonObject(field) ||
            typeof field.digest !== 'string' ||
            Object.keys(field).some((name) => name !== 'digest'))
        )
          return `${label} when.plugin must specify digest.`;
        break;
      default:
        return `${label} has unsupported condition "${key}".`;
    }
  }
  return null;
}

function normalizeSelector(value: unknown): RouteSelector {
  const item = value as Record<string, unknown>;
  const when = Object.fromEntries(
    Object.entries(item.when as Record<string, unknown>).flatMap(([key, field]) => {
      if (field === null) return [];
      if (key === 'classifier' && isJsonObject(field)) {
        return [[key, Object.fromEntries(Object.entries(field).filter(([, entry]) => entry !== null))]];
      }
      return [[key, field]];
    })
  );
  return {
    id: item.id as string,
    when,
    ...(typeof item.route === 'string' && item.route.trim() ? { route: item.route.trim() } : {}),
    ...(Array.isArray(item.tags) ? { tags: item.tags } : {})
  } as RouteSelector;
}
