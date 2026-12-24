import type { PricingRevision } from './pricing.js';
import type { PricingSource, PricingSourceSnapshot, ReferenceCatalog } from './pricingSources.js';
import { formatDate } from '#lib/format.js';

export const STANDARD_SYNC_INTERVALS: Record<string, string> = {
  '86400': 'Every 24 hours',
  '43200': 'Every 12 hours',
  '21600': 'Every 6 hours',
  '': 'Manual only'
};

export function syncScheduleOptions(currentSeconds?: number | null): Record<string, string> {
  const key = currentSeconds != null ? String(currentSeconds) : '';
  if (key && !(key in STANDARD_SYNC_INTERVALS)) {
    return { [key]: `Every ${formatDuration(currentSeconds! * 1000)}`, ...STANDARD_SYNC_INTERVALS };
  }
  return STANDARD_SYNC_INTERVALS;
}

export function sourceFormatLabel(source: Pick<PricingSource, 'format'>) {
  return source.format === 'catalog' ? 'Signed reference catalog' : 'Price list';
}

export function sourceAddress(source: Pick<PricingSource, 'url'>) {
  return source.url ?? 'Catalog bundled with this release';
}

export function catalogProvenanceLabel(snapshot: Pick<PricingSourceSnapshot, 'catalog'>): string {
  const catalog = snapshot.catalog;
  if (!catalog) return '';
  return `Catalog published ${formatDate(catalog.published_at)} · signed by ${catalog.key_id} · ${catalog.sha256.slice(0, 12)}…`;
}

export function bundledCatalogHint(catalog: ReferenceCatalog | undefined) {
  if (!catalog) {
    return 'Leave empty to use the catalog bundled with this release. Remote catalogs require a matching .sig file.';
  }
  return `Leave empty to use the catalog bundled with this release (${catalog.model_count} models across ${catalog.vendor_count} vendors, published ${formatDate(catalog.published_at)}). Remote catalogs require a matching .sig file.`;
}

export function formatDuration(ms: number): string {
  const abs = Math.max(0, Math.round(ms / 1000));
  if (abs < 60) return `${abs}s`;
  const days = Math.floor(abs / 86400);
  const hours = Math.floor((abs % 86400) / 3600);
  const minutes = Math.floor((abs % 3600) / 60);
  if (days > 0) return hours > 0 ? `${days}d ${hours}h` : `${days}d`;
  if (hours > 0) return minutes > 0 ? `${hours}h ${minutes}m` : `${hours}h`;
  return `${minutes}m`;
}

export function formatSyncTiming(
  source: Pick<PricingSource, 'enabled' | 'sync_interval_seconds' | 'last_sync_at' | 'next_sync_at'>,
  now: Date = new Date()
): string {
  const parts: string[] = [];
  if (source.last_sync_at) {
    const elapsed = now.getTime() - new Date(source.last_sync_at).getTime();
    parts.push(
      elapsed >= 0 && elapsed < 7 * 86400 * 1000
        ? `Last checked ${formatDuration(elapsed)} ago`
        : `Last checked ${formatDate(source.last_sync_at)}`
    );
  } else {
    parts.push('Not yet checked');
  }

  if (!source.enabled) {
    parts.push('Sync paused');
  } else if (source.sync_interval_seconds == null) {
    parts.push('Manual only');
  } else if (source.next_sync_at) {
    const remaining = new Date(source.next_sync_at).getTime() - now.getTime();
    parts.push(remaining <= 0 ? 'Next check due' : `Next check in ${formatDuration(remaining)}`);
  }

  return parts.join(' · ');
}

export function activeRevisionBanner(
  source: Pick<PricingSource, 'name' | 'format' | 'url' | 'created_by'>,
  latestRevision: PricingRevision | undefined,
  catalog: ReferenceCatalog | undefined
): string | null {
  if (!latestRevision || latestRevision.source_name !== source.name) return null;
  const currency = latestRevision.prices[0]?.currency;
  const parts = [`Active in Revision ${latestRevision.revision}`];
  if (source.format === 'catalog' && source.url == null && catalog) {
    parts.push(`${catalog.model_count} models across ${catalog.vendor_count} vendors`);
  } else {
    parts.push(`${latestRevision.prices.length} prices`);
  }
  if (currency) parts.push(currency);
  if (latestRevision.created_by == null) {
    parts.push(latestRevision.revision === 1 ? 'Seeded automatically at startup' : 'Published automatically by sync');
  }
  return parts.join(' · ');
}

export function revisionAuthorLabel(createdBy: string | null | undefined): string {
  return createdBy ? createdBy : 'System (automatic)';
}
