import type { LiveRefreshIntervalOption } from '#lib/components/LiveRefreshControl.svelte';
import type { RequestPollInterval } from '#lib/domain/requests/api.js';
import { formatInteger } from '#lib/format.js';

export const HISTORY_POLL_OPTIONS: readonly LiveRefreshIntervalOption[] = [
  { value: false, label: 'Off' },
  { value: 10_000, label: '10s' },
  { value: 30_000, label: '30s' }
];

export function normalizePollInterval(interval: number | false): RequestPollInterval {
  if (interval === 10_000 || interval === 30_000) return interval;
  return false;
}

export function errorBadgeLabel(count: number): string {
  return count === 1 ? '1 error' : `${formatInteger(count)} errors`;
}
