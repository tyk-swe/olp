import { resolve } from '$app/paths';
import type { ProviderHealth } from '#lib/features/health/api.js';
import { requestUrl } from '#lib/features/usage/history/requestListState.js';

export type ProviderCardBusy = 'probe' | 'disable' | 'activate';

export type ProviderCardFeedback = {
  readonly tone: 'success' | 'danger';
  readonly message: string;
  readonly conflict?: boolean;
};

const DEGRADED_STATUSES = new Set(['degraded', 'unavailable', 'unhealthy']);

export function isDegradedProvider(provider: ProviderHealth): boolean {
  if (provider.provider_state === 'disabled') return false;
  const status = provider.status.toLowerCase();
  if (status === 'disabled') return false;
  return DEGRADED_STATUSES.has(status) || provider.active_probe?.status === 'unhealthy';
}

export function providerRequestsHref(providerId: string, windowMinutes: number, observedAt: number): string {
  const anchorMs = observedAt > 0 ? observedAt : Date.now();
  const startedAfter = new Date(anchorMs - windowMinutes * 60_000).toISOString();
  const params = new URLSearchParams({ provider_id: providerId, started_after: startedAfter });
  const search = requestUrl.search(params);
  return resolve(search ? `${requestUrl.path}?${search}` : requestUrl.path);
}

export async function runWithConcurrency<T>(
  items: readonly T[],
  limit: number,
  worker: (item: T) => Promise<void>
): Promise<void> {
  if (items.length === 0) return;
  let cursor = 0;
  const workers = Array.from({ length: Math.min(Math.max(1, limit), items.length) }, async () => {
    while (cursor < items.length) {
      const index = cursor;
      cursor += 1;
      await worker(items[index]);
    }
  });
  await Promise.all(workers);
}
