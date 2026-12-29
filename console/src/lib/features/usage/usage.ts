import type { paths, components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap } from '#lib/management/http.js';
import { DEFAULT_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { compactQuery } from '#lib/management/query.js';
import type { USAGE_DIMENSIONS } from '#lib/management/enums.js';
import type { UsageFilters } from '#lib/domain/usage/api.js';

export type UsageCompleteness = components['schemas']['UsageCompletenessResponse'];

type UsageBreakdownResult = components['schemas']['UsageBreakdownResponse'];

export type UsageDimension = (typeof USAGE_DIMENSIONS)[number];

export async function usageBreakdown(
  filters: UsageFilters,
  dimension: UsageDimension,
  signal?: AbortSignal
): Promise<UsageBreakdownResult> {
  return unwrap(
    await apiClient.GET('/api/v1/usage/breakdown', {
      params: { query: compactQuery({ ...filters, dimension, limit: DEFAULT_PAGE_SIZE }) },
      signal
    })
  );
}

export async function usageCompleteness(filters: UsageFilters, signal?: AbortSignal): Promise<UsageCompleteness> {
  return unwrap(
    await apiClient.GET('/api/v1/usage/completeness', { params: { query: compactQuery(filters) }, signal })
  );
}

export type UsageComparisonFilters = UsageFilters & { project_id: string };

export async function usageComparison(filters: UsageComparisonFilters, signal?: AbortSignal) {
  return unwrap(
    await apiClient.GET('/api/v1/usage/comparison', {
      params: { query: { ...compactQuery(filters), project_id: filters.project_id } },
      signal
    })
  );
}

export async function unpricedBreakdown(filters: UsageFilters, signal?: AbortSignal) {
  return unwrap(
    await apiClient.GET('/api/v1/usage/unpriced-breakdown', { params: { query: compactQuery(filters) }, signal })
  );
}

export async function exportUsageCsv(
  filters: UsageFilters,
  dimension: UsageDimension,
  signal?: AbortSignal
): Promise<string> {
  return unwrap(
    await apiClient.GET('/api/v1/usage/export.csv', {
      params: { query: compactQuery({ ...filters, dimension }) },
      parseAs: 'text',
      signal
    })
  ) as string;
}

export type RoutingReportFilters = Pick<
  paths['/api/v1/usage/selector-savings']['get']['parameters']['query'],
  'start' | 'end' | 'route' | 'project_id'
>;
export const selectorSavings = async (filters: RoutingReportFilters, signal?: AbortSignal) =>
  unwrap(await apiClient.GET('/api/v1/usage/selector-savings', { params: { query: compactQuery(filters) }, signal }));
export const shadowExperiments = async (filters: RoutingReportFilters, signal?: AbortSignal) =>
  unwrap(await apiClient.GET('/api/v1/usage/shadow-experiments', { params: { query: compactQuery(filters) }, signal }));

export type CacheStatistics = components['schemas']['CacheStatistics'];
export type CacheStatisticsFilters = NonNullable<paths['/api/v1/cache/statistics']['get']['parameters']['query']>;

export function cacheStatisticsFilters(filters: UsageFilters): CacheStatisticsFilters {
  return compactQuery({
    start: filters.start,
    end: filters.end,
    project_id: filters.project_id,
    route: filters.route,
    api_key_id: filters.api_key_id,
    model: filters.model,
    operation: filters.operation
  });
}

export async function cacheStatistics(filters: CacheStatisticsFilters, signal?: AbortSignal): Promise<CacheStatistics> {
  return unwrap(await apiClient.GET('/api/v1/cache/statistics', { params: { query: compactQuery(filters) }, signal }));
}

export const usageKeys = {
  routing: (kind: 'savings' | 'shadows', filters: RoutingReportFilters) => ['usage', 'routing', kind, filters] as const,
  report: (applied: string) => ['usage', applied] as const,
  telemetry: (applied: string) => ['usage', 'telemetry', applied] as const,
  telemetryBreakdown: (applied: string) => ['usage', 'telemetry-breakdown', applied] as const,
  feedback: (applied: string) => ['usage', 'feedback', applied] as const,
  feedbackBreakdown: (applied: string) => ['usage', 'feedback-breakdown', applied] as const,
  cacheStatistics: (filters: CacheStatisticsFilters) => ['usage', 'cache-statistics', filters] as const,
  comparison: (filters: UsageFilters | null) => ['usage', 'comparison', filters] as const,
  unpriced: (filters: UsageFilters) => ['usage', 'unpriced', filters] as const,
  reconciliation: (start: string, end: string) => ['usage', 'reconciliation', start, end] as const
};
