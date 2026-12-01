import type { paths } from '#lib/management/schema.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { apiProblem, unwrap } from '#lib/management/http.js';
import { DEFAULT_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { compactQuery } from '#lib/management/query.js';
import type { USAGE_DIMENSIONS } from '#lib/management/enums.js';

export type UsagePoint = components['schemas']['UsagePointResponse'];
export type UsageCompleteness =
  components['schemas']['UsageCompletenessResponse'];
export type UsageFilters =
  paths['/api/v1/usage/summary']['get']['parameters']['query'];

type UsageSummary = components['schemas']['UsageSummaryResponse'];
type UsageSeriesResult = components['schemas']['UsageTimeSeriesResponse'];
type UsageBreakdownResult = components['schemas']['UsageBreakdownResponse'];

export async function usageSummary(
  filters: UsageFilters,
  signal?: AbortSignal
): Promise<UsageSummary> {
  const { data, error, response } = await apiClient.GET(
    '/api/v1/usage/summary',
    {
      params: { query: compactQuery(filters) },
      signal
    }
  );
  return unwrap({ data, error, response });
}

export async function usageSeries(
  filters: UsageFilters,
  granularity: 'hour' | 'day',
  signal?: AbortSignal
): Promise<UsageSeriesResult> {
  const { data, error, response } = await apiClient.GET(
    '/api/v1/usage/time-series',
    { params: { query: compactQuery({ ...filters, granularity }) }, signal }
  );
  return unwrap({ data, error, response });
}

export type UsageDimension = (typeof USAGE_DIMENSIONS)[number];

export async function usageBreakdown(
  filters: UsageFilters,
  dimension: UsageDimension,
  signal?: AbortSignal
): Promise<UsageBreakdownResult> {
  const { data, error, response } = await apiClient.GET(
    '/api/v1/usage/breakdown',
    {
      params: {
        query: compactQuery({ ...filters, dimension, limit: DEFAULT_PAGE_SIZE })
      },
      signal
    }
  );
  return unwrap({ data, error, response });
}

export async function usageCompleteness(
  filters: UsageFilters,
  signal?: AbortSignal
): Promise<UsageCompleteness> {
  const { data, error, response } = await apiClient.GET(
    '/api/v1/usage/completeness',
    { params: { query: compactQuery(filters) }, signal }
  );
  return unwrap({ data, error, response });
}

export type UsageComparisonFilters = UsageFilters & { project_id: string };

export async function usageComparison(
  filters: UsageComparisonFilters,
  signal?: AbortSignal
) {
  return unwrap(
    await apiClient.GET('/api/v1/usage/comparison', {
      params: {
        query: { ...compactQuery(filters), project_id: filters.project_id }
      },
      signal
    })
  );
}

export async function unpricedBreakdown(
  filters: UsageFilters,
  signal?: AbortSignal
) {
  return unwrap(
    await apiClient.GET('/api/v1/usage/unpriced-breakdown', {
      params: { query: compactQuery(filters) },
      signal
    })
  );
}

export async function exportUsageCsv(
  filters: UsageFilters,
  dimension: UsageDimension
): Promise<string> {
  const { data, error, response } = await apiClient.GET(
    '/api/v1/usage/export.csv',
    {
      params: { query: compactQuery({ ...filters, dimension }) },
      parseAs: 'text'
    }
  );
  if (!response.ok) throw apiProblem(error, response);
  return data as string;
}

export type RoutingReportFilters = Pick<
  paths['/api/v1/usage/selector-savings']['get']['parameters']['query'],
  'start' | 'end' | 'route' | 'project_id'
>;
export const selectorSavings = async (
  filters: RoutingReportFilters,
  signal?: AbortSignal
) =>
  unwrap(
    await apiClient.GET('/api/v1/usage/selector-savings', {
      params: { query: compactQuery(filters) },
      signal
    })
  );
export const shadowExperiments = async (
  filters: RoutingReportFilters,
  signal?: AbortSignal
) =>
  unwrap(
    await apiClient.GET('/api/v1/usage/shadow-experiments', {
      params: { query: compactQuery(filters) },
      signal
    })
  );
