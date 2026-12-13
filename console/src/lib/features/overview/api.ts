import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap } from '#lib/management/http.js';
import { usageActivity } from '#lib/domain/usage/api.js';
import { defaultUsageState } from '#lib/features/usage/reports/usageState.js';
import {
  completenessFromSummary,
  presentUsageCompleteness
} from '#lib/features/usage/reports/completenessPresentation.js';

export type Overview = components['schemas']['OverviewResponse'];

export async function getOverview(signal?: AbortSignal): Promise<Overview> {
  return unwrap(await apiClient.GET('/api/v1/overview', { signal }));
}

export async function getTraffic(signal: AbortSignal) {
  const period = defaultUsageState();
  const { summary, points } = await usageActivity(period.filters, period.granularity, signal);
  const completeness = presentUsageCompleteness(completenessFromSummary(summary));
  return { period, count: summary.request_count, points, completeness };
}

export type Traffic = Awaited<ReturnType<typeof getTraffic>>;

const root = ['overview'] as const;

export const overviewKeys = {
  root,
  summary: () => [...root, 'summary'] as const,
  traffic: () => [...root, 'traffic'] as const
};
