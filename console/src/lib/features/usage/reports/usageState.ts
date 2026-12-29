import {
  attributionRowsProblem,
  normalizeAttributionMatch,
  parseAttributionParam,
  readAttributionRows,
  rowsToAttributionParams,
  type AttributionMatch,
  type AttributionRow
} from '#lib/features/usage/attributionFilter.js';
import { sessionFilterProblem } from '#lib/features/usage/sessionFilter.js';
import type { ReadonlyURLSearchParams } from '$app/state';
import { instant } from '#lib/management/query.js';
import { USAGE_DIMENSIONS } from '#lib/management/enums.js';
import type { UsageFilters } from '#lib/domain/usage/api.js';
import type { UsageDimension } from '#lib/features/usage/usage.js';
import { dateTimeLocalValue } from '#lib/format.js';
import { timeOrder, timeValid } from '#lib/listing/filters.js';

const scalarResources = [
  'route',
  'model',
  'provider_id',
  'api_key_id',
  'project_id',
  'session_id',
  'operation',
  'attribution_key',
  'attribution_value'
] as const;

export const USAGE_CHART_METRICS = ['requests', 'cost', 'tokens', 'latency', 'error_rate', 'feedback'] as const;
export type UsageChartMetric = (typeof USAGE_CHART_METRICS)[number];

export type UsageState = {
  filters: UsageFilters;
  dimension: UsageDimension;
  granularity: 'hour' | 'day';
  metric?: UsageChartMetric;
};

export type UsageDraft = {
  start: string;
  end: string;
  route: string;
  model: string;
  provider_id: string;
  api_key_id: string;
  project_id: string;
  session_id: string;
  operation: string;
  attribution_key: string;
  attribution_value: string;
  attributions: AttributionRow[];
  attribution_match: AttributionMatch;
  dimension: UsageDimension;
  granularity: 'hour' | 'day';
};

export const dimensionLabels: Record<UsageDimension, string> = {
  route: 'Route',
  provider: 'Provider',
  end_user: 'End user (digest)',
  model: 'Model',
  model_family: 'Model family',
  estimate_provenance: 'Estimate provenance',
  api_key: 'API key',
  operation: 'Operation',
  attribution: 'Attribution',
  project: 'Project',
  session: 'Session'
};

export const filterLabels: Record<string, string> = {
  start: 'From',
  end: 'To',
  route: 'Route',
  model: 'Model',
  provider_id: 'Provider ID',
  api_key_id: 'API key ID',
  project_id: 'Project ID',
  session_id: 'Session ID',
  operation: 'Operation',
  attribution_key: 'Attribution key',
  attribution_value: 'Attribution value',
  attribution: 'Attribution tags',
  attribution_match: 'Tag match'
} satisfies Record<keyof UsageFilters, string>;

export function defaultUsageState(now = new Date()): UsageState {
  return {
    filters: { start: new Date(now.valueOf() - 24 * 60 * 60 * 1000).toISOString(), end: now.toISOString() },
    dimension: 'route',
    granularity: 'hour',
    metric: 'requests'
  };
}

/** The report Clear returns to: the default window and filters, keeping the
 * chosen axes. Clearing drops the attribution key, which the attribution
 * breakdown requires, so that breakdown falls back to routes. */
export function clearedUsageState(
  draft: Pick<UsageDraft, 'dimension' | 'granularity'>,
  now = new Date(),
  metric: UsageChartMetric = 'requests'
): UsageState {
  return {
    ...defaultUsageState(now),
    dimension: draft.dimension === 'attribution' ? 'route' : draft.dimension,
    granularity: draft.granularity,
    metric
  };
}

function usageInstant(value: string, fromUrl: boolean): string | undefined {
  if (!timeValid(value, fromUrl)) return undefined;
  const normalized = instant(value);
  if (normalized === undefined) return undefined;
  const fraction = /\.(\d{4,9})(?:Z|[+-]\d{2}:\d{2})?$/i.exec(value)?.[1];
  if (fraction === undefined) return normalized;
  return `${normalized.slice(0, 19)}.${fraction}Z`;
}

export function effectiveAttributionBreakdownKey(filters: UsageFilters): string {
  if (filters.attribution_key?.trim()) return filters.attribution_key.trim();
  if (filters.attribution && filters.attribution.length === 1) {
    return parseAttributionParam(filters.attribution[0]).key;
  }
  return '';
}

export function usageProblem(state: UsageState): string | null {
  const { start, end, session_id, attribution_key, attribution_value, attribution, attribution_match } = state.filters;
  if (attribution && attribution.length > 0) {
    const rows = attribution.map(parseAttributionParam);
    const attrErr = attributionRowsProblem(rows, attribution_match, session_id);
    if (attrErr) return attrErr;
  }
  const conflict = sessionFilterProblem(session_id, attribution_key, attribution_value);
  if (conflict) return conflict;
  if (!timeValid(start, true) || !timeValid(end, true)) return 'Enter valid start and end times.';
  if (timeOrder(start) >= timeOrder(end)) return 'End must be after start.';
  if (state.dimension === 'attribution' && !effectiveAttributionBreakdownKey(state.filters))
    return 'The attribution breakdown needs an attribution key.';
  return null;
}

export function readUsageState(search: ReadonlyURLSearchParams | URLSearchParams, defaults: UsageState): UsageState {
  const start = search.get('start')?.trim() || defaults.filters.start;
  const end = search.get('end')?.trim() || defaults.filters.end;
  const filters: UsageFilters = { start: usageInstant(start, true) ?? start, end: usageInstant(end, true) ?? end };
  for (const field of scalarResources) {
    const value = search.get(field)?.trim();
    if (value)
      filters[field] =
        field === 'provider_id' || field === 'api_key_id' || field === 'project_id' ? value.toLowerCase() : value;
  }
  const rawAttrs = search
    .getAll('attribution')
    .map((v) => v.trim())
    .filter(Boolean);
  if (rawAttrs.length > 0) {
    filters.attribution = rawAttrs;
  }
  const match = search.get('attribution_match')?.trim().toLowerCase();
  if (match === 'any') {
    filters.attribution_match = 'any';
  }
  return {
    filters,
    dimension: USAGE_DIMENSIONS.find((value) => value === search.get('dimension')) ?? 'route',
    granularity: search.get('granularity') === 'day' ? 'day' : 'hour',
    metric: USAGE_CHART_METRICS.find((value) => value === search.get('metric')) ?? defaults.metric ?? 'requests'
  };
}

export function usageSearch(state: UsageState): string {
  const search = new URLSearchParams({ start: state.filters.start, end: state.filters.end });
  for (const field of scalarResources) {
    const value = state.filters[field];
    if (value) search.set(field, value);
  }
  if (state.filters.attribution && state.filters.attribution.length > 0) {
    for (const entry of state.filters.attribution) {
      if (entry) search.append('attribution', entry);
    }
  }
  if (state.filters.attribution_match === 'any') {
    search.set('attribution_match', 'any');
  }
  search.set('dimension', state.dimension);
  search.set('granularity', state.granularity);
  if (state.metric && state.metric !== 'requests') {
    search.set('metric', state.metric);
  }
  return search.toString();
}

export function usageDraft(state: UsageState): UsageDraft {
  const params = new URLSearchParams(usageSearch(state));
  return {
    start: dateTimeLocalValue(state.filters.start),
    end: dateTimeLocalValue(state.filters.end),
    route: state.filters.route ?? '',
    model: state.filters.model ?? '',
    provider_id: state.filters.provider_id ?? '',
    api_key_id: state.filters.api_key_id ?? '',
    project_id: state.filters.project_id ?? '',
    session_id: state.filters.session_id ?? '',
    operation: state.filters.operation ?? '',
    attribution_key: state.filters.attribution_key ?? '',
    attribution_value: state.filters.attribution_value ?? '',
    attributions: readAttributionRows(params),
    attribution_match: normalizeAttributionMatch(state.filters.attribution_match),
    dimension: state.dimension,
    granularity: state.granularity
  };
}

export function draftToSearchParams(
  draft: UsageDraft,
  range?: Pick<UsageState['filters'], 'start' | 'end'>
): URLSearchParams {
  const params = new URLSearchParams();
  params.set('start', range?.start ?? draft.start);
  params.set('end', range?.end ?? draft.end);
  params.set('dimension', draft.dimension);
  params.set('granularity', draft.granularity);
  for (const field of [
    'route',
    'model',
    'provider_id',
    'api_key_id',
    'project_id',
    'session_id',
    'operation'
  ] as const) {
    const val = draft[field].trim();
    if (val) params.set(field, val);
  }
  const activeRows = draft.attributions.filter((row) => row.key.trim() || row.value.trim());
  for (const serialized of rowsToAttributionParams(activeRows)) {
    params.append('attribution', serialized);
  }
  if (activeRows.length > 1 && draft.attribution_match === 'any') {
    params.set('attribution_match', 'any');
  }
  const breakdownKey = draft.attribution_key.trim();
  if (draft.dimension === 'attribution' && breakdownKey && activeRows.length !== 1) {
    params.set('attribution_key', breakdownKey);
  }
  return params;
}

export function applyUsageDraft(draft: UsageDraft, applied: UsageState): UsageState {
  const state = readUsageState(draftToSearchParams(draft), applied);
  for (const field of ['start', 'end'] as const) {
    state.filters[field] =
      timeValid(applied.filters[field], true) && draft[field] === dateTimeLocalValue(applied.filters[field])
        ? applied.filters[field]
        : (usageInstant(draft[field], false) ?? draft[field]);
  }
  return state;
}
