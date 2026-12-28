import { formatDate } from '#lib/format.js';
import type { RevisionSummary } from './publicationApi.js';

export function formatRevisionHeading(item: Pick<RevisionSummary, 'id' | 'current' | 'labels'>): string {
  const tags = [item.current ? 'current' : '', ...item.labels].filter(Boolean);
  const suffix = tags.length ? ` (${tags.join(', ')})` : '';
  return `${item.id.slice(0, 8)}${suffix}`;
}

export function formatRevisionLabel(item: Pick<RevisionSummary, 'id' | 'current' | 'labels' | 'created_at'>): string {
  return `${formatRevisionHeading(item)} · ${formatDate(item.created_at)}`;
}
