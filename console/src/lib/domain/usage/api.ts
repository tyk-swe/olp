import type { components, paths } from '#lib/management/schema.js';
import type { USAGE_DIMENSIONS } from '#lib/management/enums.js';
import { unwrap } from '#lib/management/http.js';
import { DEFAULT_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { compactQuery } from '#lib/management/query.js';
import { apiClient } from '#lib/session/client.js';

export type UsageFilters = paths['/api/v1/usage/summary']['get']['parameters']['query'];
export type UsagePoint = components['schemas']['UsagePointResponse'];
export type UsageSummary = components['schemas']['UsageSummaryResponse'];
export type UsageTelemetry = components['schemas']['UsageTelemetryResponse'];
export type UsageTelemetryPoint = components['schemas']['TelemetryPointResponse'];
export type UsageTelemetryBreakdown = components['schemas']['UsageTelemetryBreakdownResponse'];
export type UsageFeedback = components['schemas']['UsageFeedbackResponse'];
export type UsageFeedbackMetrics = components['schemas']['FeedbackMetrics'];
export type UsageFeedbackDistribution = components['schemas']['FeedbackDistribution'];
export type UsageFeedbackPoint = components['schemas']['FeedbackPointResponse'];
export type UsageFeedbackBreakdown = components['schemas']['UsageFeedbackBreakdownResponse'];
export type GuardrailAnalyticsFilters = paths['/api/v1/usage/guardrails']['get']['parameters']['query'];
export type GuardrailAnalytics = components['schemas']['GuardrailAnalyticsResponse'];
export type GuardrailAnalyticsMetrics = components['schemas']['GuardrailAnalyticsMetrics'];
export type GuardrailAnalyticsPoint = components['schemas']['GuardrailAnalyticsPointResponse'];
export type GuardrailAnalyticsBreakdown = components['schemas']['GuardrailAnalyticsBreakdownResponse'];
export type GuardrailAnalyticsBreakdownItem = components['schemas']['GuardrailAnalyticsBreakdownItemResponse'];
export type GuardrailOutcomeCounts = components['schemas']['GuardrailOutcomeCounts'];
export type GuardrailBreakdownDimension = NonNullable<
  paths['/api/v1/usage/guardrails/breakdown']['get']['parameters']['query']['dimension']
>;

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

export async function usageTelemetryBreakdown(
  filters: UsageFilters,
  dimension: (typeof USAGE_DIMENSIONS)[number],
  signal?: AbortSignal
): Promise<UsageTelemetryBreakdown> {
  return unwrap(
    await apiClient.GET('/api/v1/usage/telemetry/breakdown', {
      params: { query: compactQuery({ ...filters, dimension, limit: DEFAULT_PAGE_SIZE }) },
      signal
    })
  );
}

export async function usageFeedback(
  filters: UsageFilters,
  granularity: 'hour' | 'day',
  signal?: AbortSignal
): Promise<UsageFeedback> {
  return unwrap(
    await apiClient.GET('/api/v1/usage/feedback', {
      params: { query: { ...compactQuery(filters), granularity } },
      signal
    })
  );
}

export async function usageFeedbackBreakdown(
  filters: UsageFilters,
  dimension: (typeof USAGE_DIMENSIONS)[number],
  signal?: AbortSignal
): Promise<UsageFeedbackBreakdown> {
  return unwrap(
    await apiClient.GET('/api/v1/usage/feedback/breakdown', {
      params: { query: compactQuery({ ...filters, dimension, limit: DEFAULT_PAGE_SIZE }) },
      signal
    })
  );
}

export async function guardrailAnalytics(
  filters: GuardrailAnalyticsFilters,
  granularity: 'hour' | 'day',
  signal?: AbortSignal
): Promise<GuardrailAnalytics> {
  return unwrap(
    await apiClient.GET('/api/v1/usage/guardrails', {
      params: { query: { ...compactQuery(filters), granularity } },
      signal
    })
  );
}

export async function guardrailAnalyticsBreakdown(
  filters: GuardrailAnalyticsFilters,
  dimension: GuardrailBreakdownDimension,
  signal?: AbortSignal
): Promise<GuardrailAnalyticsBreakdown> {
  return unwrap(
    await apiClient.GET('/api/v1/usage/guardrails/breakdown', {
      params: { query: compactQuery({ ...filters, dimension, limit: DEFAULT_PAGE_SIZE }) },
      signal
    })
  );
}
