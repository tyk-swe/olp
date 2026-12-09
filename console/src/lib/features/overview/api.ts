import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap } from '#lib/management/http.js';

export type Overview = components['schemas']['OverviewResponse'];

export async function getOverview(signal?: AbortSignal): Promise<Overview> {
  return unwrap(await apiClient.GET('/api/v1/overview', { signal }));
}
