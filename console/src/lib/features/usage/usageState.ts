import type { ReadonlyURLSearchParams } from '$app/state';
import { instant } from '#lib/management/query.js';
import { USAGE_DIMENSIONS } from '#lib/management/enums.js';
import type {
  UsageDimension,
  UsageFilters
} from '#lib/features/usage/usage.js';
import { dateTimeLocalValue } from '#lib/format.js';
import { timeOrder, timeValid, UUID } from '#lib/listing/filters.js';

const resources = [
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

export type UsageState = {
  filters: UsageFilters;
  dimension: UsageDimension;
  granularity: 'hour' | 'day';
};

export type UsageDraft = Required<UsageFilters> &
  Pick<UsageState, 'dimension' | 'granularity'>;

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
  attribution_value: 'Attribution value'
} satisfies Record<keyof UsageFilters, string>;

export function defaultUsageState(now = new Date()): UsageState {
  return {
    filters: {
      start: new Date(now.valueOf() - 24 * 60 * 60 * 1000).toISOString(),
      end: now.toISOString()
    },
    dimension: 'route',
    granularity: 'hour'
  };
}

/** The report Clear returns to: the default window and filters, keeping the
 * chosen axes. Clearing drops the attribution key, which the attribution
 * breakdown requires, so that breakdown falls back to routes. */
export function clearedUsageState(
  draft: Pick<UsageDraft, 'dimension' | 'granularity'>,
  now = new Date()
): UsageState {
  return {
    ...defaultUsageState(now),
    dimension: draft.dimension === 'attribution' ? 'route' : draft.dimension,
    granularity: draft.granularity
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

export function usageProblem(state: UsageState): string | null {
  const {
    start,
    end,
    provider_id,
    api_key_id,
    project_id,
    session_id,
    attribution_key,
    attribution_value
  } = state.filters;
  if (session_id && attribution_key && attribution_key !== 'session')
    return 'The session filter conflicts with the attribution key.';
  if (session_id && attribution_value && attribution_value !== session_id)
    return 'The session filter conflicts with the attribution value.';
  if (!timeValid(start, true) || !timeValid(end, true))
    return 'Enter valid start and end times.';
  if (timeOrder(start) >= timeOrder(end)) return 'End must be after start.';
  if (provider_id && !UUID.test(provider_id))
    return 'Provider ID must be a UUID.';
  if (api_key_id && !UUID.test(api_key_id)) return 'API key ID must be a UUID.';
  if (project_id && !UUID.test(project_id)) return 'Project ID must be a UUID.';
  if (attribution_value && !attribution_key)
    return 'An attribution value needs its attribution key.';
  if (state.dimension === 'attribution' && !attribution_key)
    return 'The attribution breakdown needs an attribution key.';
  return null;
}

export function readUsageState(
  search: ReadonlyURLSearchParams,
  defaults: UsageState
): UsageState {
  const start = search.get('start')?.trim() || defaults.filters.start;
  const end = search.get('end')?.trim() || defaults.filters.end;
  const filters: UsageFilters = {
    start: usageInstant(start, true) ?? start,
    end: usageInstant(end, true) ?? end
  };
  for (const field of resources) {
    const value = search.get(field)?.trim();
    if (value)
      filters[field] =
        field === 'provider_id' ||
        field === 'api_key_id' ||
        field === 'project_id'
          ? value.toLowerCase()
          : value;
  }
  return {
    filters,
    dimension:
      USAGE_DIMENSIONS.find((value) => value === search.get('dimension')) ??
      'route',
    granularity: search.get('granularity') === 'day' ? 'day' : 'hour'
  };
}

export function usageSearch(state: UsageState): string {
  const search = new URLSearchParams({
    start: state.filters.start,
    end: state.filters.end
  });
  for (const field of resources) {
    const value = state.filters[field];
    if (value) search.set(field, value);
  }
  search.set('dimension', state.dimension);
  search.set('granularity', state.granularity);
  return search.toString();
}

export function usageDraft(state: UsageState): UsageDraft {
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
    dimension: state.dimension,
    granularity: state.granularity
  };
}

export function applyUsageDraft(
  draft: UsageDraft,
  applied: UsageState
): UsageState {
  const state = readUsageState(new URLSearchParams(draft), applied);
  for (const field of ['start', 'end'] as const) {
    state.filters[field] =
      timeValid(applied.filters[field], true) &&
      draft[field] === dateTimeLocalValue(applied.filters[field])
        ? applied.filters[field]
        : (usageInstant(draft[field], false) ?? draft[field]);
  }
  return state;
}
