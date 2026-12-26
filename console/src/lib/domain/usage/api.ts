import type { components, paths } from '#lib/management/schema.js';
import { unwrap } from '#lib/management/http.js';
import { compactQuery } from '#lib/management/query.js';
import { apiClient } from '#lib/session/client.js';

export type UsageFilters = paths['/api/v1/usage/summary']['get']['parameters']['query'];
export type UsagePoint = components['schemas']['UsagePointResponse'];
export type UsageSummary = components['schemas']['UsageSummaryResponse'];
export type UsageTelemetry = components['schemas']['UsageTelemetryResponse'];
export type UsageTelemetryPoint = components['schemas']['TelemetryPointResponse'];
export type UsageTelemetryMetrics = components['schemas']['TelemetryMetrics'];
export type UsageTelemetryCoverage = components['schemas']['TelemetryCoverageResponse'];

export async function usageActivity(filters: UsageFilters, granularity: 'hour' | 'day', signal: AbortSignal) {
  const query = compactQuery(filters);
  const [summary, series] = await Promise.all([
    apiClient.GET('/api/v1/usage/summary', { params: { query }, signal }),
    apiClient.GET('/api/v1/usage/time-series', { params: { query: { ...query, granularity } }, signal })
  ]);
  return { summary: unwrap(summary), points: unwrap(series).items };
}

export async function usageTelemetry(
  filters: UsageFilters,
  granularity: 'hour' | 'day',
  signal?: AbortSignal
): Promise<UsageTelemetry> {
  return unwrap(
    await apiClient.GET('/api/v1/usage/telemetry', {
      params: { query: { ...compactQuery(filters), granularity } },
      signal
    })
  );
}
