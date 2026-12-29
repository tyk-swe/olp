import { resolve } from '$app/paths';
import { parseAttributionParam, serializeAttributionRow } from '#lib/features/usage/attributionFilter.js';
import { requestUrl, type CacheResultFilter } from '#lib/features/usage/history/requestListState.js';
import type { UsageDimension } from '#lib/features/usage/usage.js';
import { effectiveAttributionBreakdownKey, type UsageState } from './usageState.js';

const DIMENSION_SENTINELS: Partial<Record<UsageDimension, string>> = {
  api_key: 'system',
  project: 'unassigned',
  session: 'unidentified'
};

export function isUsageDimensionSentinel(dimension: UsageDimension, value: string): boolean {
  const sentinel = DIMENSION_SENTINELS[dimension];
  return sentinel !== undefined && value === sentinel;
}

/**
 * Builds a `/requests` URL pre-filtered to the active usage time window,
 * active compatible usage filters, and the selected breakdown row dimension.
 */
export function usageRowRequestsHref(
  dimension: UsageDimension,
  value: string,
  applied: UsageState,
  options: { ratedOnly?: boolean } = {}
): string {
  const params = new URLSearchParams();
  const { filters } = applied;

  if (filters.start) params.set('started_after', filters.start);
  if (filters.end) params.set('started_before', filters.end);
  appendRequestFilters(params, filters);

  const hasMultiTag = Boolean(filters.attribution?.length);
  const trimmed = value.trim();
  if (trimmed && !isUsageDimensionSentinel(dimension, trimmed)) {
    switch (dimension) {
      case 'route':
        params.set('route', trimmed);
        break;
      case 'provider':
        params.set('provider_id', trimmed);
        break;
      case 'api_key':
        params.set('api_key_id', trimmed);
        break;
      case 'project':
        params.set('project_id', trimmed);
        break;
      case 'session':
        params.set('session_id', trimmed);
        break;
      case 'model':
        params.set('model', trimmed);
        break;
      case 'operation':
        params.set('operation', trimmed);
        break;
      case 'attribution': {
        const breakdownKey = effectiveAttributionBreakdownKey(filters);
        if (breakdownKey) {
          if (hasMultiTag) {
            const existing = (filters.attribution ?? []).map(parseAttributionParam);
            const updated = existing.filter((row) => row.key !== breakdownKey);
            updated.push({ key: breakdownKey, value: trimmed });
            params.delete('attribution');
            params.delete('attribution_key');
            params.delete('attribution_value');
            for (const row of updated) {
              const serialized = serializeAttributionRow(row);
              if (serialized) params.append('attribution', serialized);
            }
          } else {
            params.set('attribution_key', breakdownKey);
            params.set('attribution_value', trimmed);
          }
        }
        break;
      }
      default:
        break;
    }
  }

  if (options.ratedOnly) params.set('has_feedback', 'true');

  const search = requestUrl.search(params);
  return resolve(search ? `${requestUrl.path}?${search}` : requestUrl.path);
}

/**
 * Builds a `/requests` URL pre-filtered to the active usage time window,
 * active compatible usage filters, and rated requests only (`has_feedback=true`).
 */
export function usageFeedbackRequestsHref(applied: UsageState): string {
  const params = new URLSearchParams();
  const { filters } = applied;

  if (filters.start) params.set('started_after', filters.start);
  if (filters.end) params.set('started_before', filters.end);
  appendRequestFilters(params, filters);
  params.set('has_feedback', 'true');

  const search = requestUrl.search(params);
  return resolve(search ? `${requestUrl.path}?${search}` : requestUrl.path);
}

/**
 * Builds a `/requests` URL pre-filtered to the active usage time window,
 * cache-statistics scope filters, and the selected response-cache outcome.
 */
export function usageCacheRequestsHref(cacheResult: CacheResultFilter, applied: UsageState): string {
  const params = new URLSearchParams();
  const { filters } = applied;

  if (filters.start) params.set('started_after', filters.start);
  if (filters.end) params.set('started_before', filters.end);
  if (filters.route) params.set('route', filters.route);
  if (filters.model) params.set('model', filters.model);
  if (filters.api_key_id) params.set('api_key_id', filters.api_key_id);
  if (filters.project_id) params.set('project_id', filters.project_id);
  if (filters.operation) params.set('operation', filters.operation);
  params.set('cache_result', cacheResult);

  const search = requestUrl.search(params);
  return resolve(search ? `${requestUrl.path}?${search}` : requestUrl.path);
}

/**
 * Builds a `/requests` URL pre-filtered to a single time-series bucket clamped
 * to the active usage range, plus active usage filters and optional error-only scope.
 */
export function usageBucketRequestsHref(
  bucket: string,
  granularity: 'hour' | 'day',
  applied: UsageState,
  options: { errorsOnly?: boolean; ratedOnly?: boolean } = {}
): string {
  const params = new URLSearchParams();
  const { filters } = applied;

  const bucketStartMs = Date.parse(bucket);
  const stepMs = granularity === 'day' ? 24 * 60 * 60 * 1000 : 60 * 60 * 1000;
  const filterStartMs = Date.parse(filters.start);
  const filterEndMs = Date.parse(filters.end);

  if (Number.isFinite(bucketStartMs)) {
    const clampedStart = Number.isFinite(filterStartMs) ? Math.max(bucketStartMs, filterStartMs) : bucketStartMs;
    const clampedEnd = Number.isFinite(filterEndMs)
      ? Math.min(bucketStartMs + stepMs, filterEndMs)
      : bucketStartMs + stepMs;
    params.set('started_after', new Date(clampedStart).toISOString());
    params.set('started_before', new Date(Math.max(clampedStart + 1000, clampedEnd)).toISOString());
  } else {
    if (filters.start) params.set('started_after', filters.start);
    if (filters.end) params.set('started_before', filters.end);
  }

  appendRequestFilters(params, filters);
  if (options.errorsOnly) params.set('status_class', 'errors');
  if (options.ratedOnly) params.set('has_feedback', 'true');

  const search = requestUrl.search(params);
  return resolve(search ? `${requestUrl.path}?${search}` : requestUrl.path);
}

function appendRequestFilters(params: URLSearchParams, filters: UsageState['filters']) {
  if (filters.route) params.set('route', filters.route);
  if (filters.provider_id) params.set('provider_id', filters.provider_id);
  if (filters.model) params.set('model', filters.model);
  if (filters.api_key_id) params.set('api_key_id', filters.api_key_id);
  if (filters.project_id) params.set('project_id', filters.project_id);
  if (filters.session_id) params.set('session_id', filters.session_id);
  if (filters.operation) params.set('operation', filters.operation);

  if (filters.attribution_key) params.set('attribution_key', filters.attribution_key);
  if (filters.attribution_value) params.set('attribution_value', filters.attribution_value);
  for (const entry of filters.attribution ?? []) {
    if (entry) params.append('attribution', entry);
  }
  if (filters.attribution_match === 'any') params.set('attribution_match', 'any');
}
