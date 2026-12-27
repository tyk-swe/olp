import { formatDate } from '#lib/format.js';
import type { RevisionSummary } from './publicationApi.js';

type RevisionTitleInput = Pick<RevisionSummary, 'id' | 'current' | 'labels'>;
type RevisionOptionInput = Pick<RevisionSummary, 'id' | 'current' | 'labels' | 'created_at'>;

export function formatRevisionTitle(item: RevisionTitleInput): string {
  const tags = [item.current ? 'current' : '', ...(item.labels ?? [])].filter(Boolean);
  const short = item.id.slice(0, 8);
  return tags.length ? `${short} (${tags.join(', ')})` : short;
}

export function formatRevisionOptionLabel(item: RevisionOptionInput): string {
  return `${formatRevisionTitle(item)} · ${formatDate(item.created_at)}`;
}
