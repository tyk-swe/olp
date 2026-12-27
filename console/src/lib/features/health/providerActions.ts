import { resolve } from '$app/paths';
import type { ProviderHealth } from '#lib/features/health/api.js';
import { requestUrl } from '#lib/features/usage/history/requestListState.js';

export type ProviderCardBusy = 'probe' | 'disable' | 'activate' | 'refresh' | 'reset_circuit';

export type ProviderCardFeedback = {
  readonly tone: 'success' | 'danger';
  readonly message: string;
  readonly kind?: 'probe' | 'mutation';
  readonly conflict?: boolean;
  readonly refreshError?: string;
  readonly refreshScope?: 'health' | 'state';
  readonly observedProbeAt?: string | null;
  readonly observedDataUpdatedAt?: number;
};

export function latestTimestamp(first?: string | null, second?: string | null): string | null {
  if (!first) return second ?? null;
  if (!second) return first;
  const firstMs = Date.parse(first);
  const secondMs = Date.parse(second);
  if (!Number.isNaN(firstMs) && !Number.isNaN(secondMs)) {
    return secondMs >= firstMs ? second : first;
  }
  return second;
}

export function isProbeFeedbackSuperseded(
  feedback: ProviderCardFeedback,
  provider: Pick<ProviderHealth, 'last_probe_at'>
): boolean {
  if (feedback.kind !== 'probe' || feedback.conflict) return false;
  if (!provider.last_probe_at) return false;
  if (!feedback.observedProbeAt) return true;
  const incomingMs = Date.parse(provider.last_probe_at);
  const observedMs = Date.parse(feedback.observedProbeAt);
  if (!Number.isNaN(incomingMs) && !Number.isNaN(observedMs)) {
    return incomingMs > observedMs;
  }
  return provider.last_probe_at !== feedback.observedProbeAt;
}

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
