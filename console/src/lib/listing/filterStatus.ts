export type ItemLabel = readonly [singular: string, plural: string];

export interface FilterStatusOptions {
  count: number;
  filtering?: boolean;
  itemLabel?: ItemLabel;
  paginated?: boolean;
  emptyMessage?: string;
}

const DEFAULT_ITEM_LABEL: ItemLabel = ['result', 'results'];

/**
 * Formats a concise, polite status message for search and filter updates
 * following WCAG 2.2 Technique ARIA22.
 */
export function formatFilterStatus({
  count,
  filtering = true,
  itemLabel = DEFAULT_ITEM_LABEL,
  paginated = false,
  emptyMessage
}: FilterStatusOptions): string {
  const [singular, plural] = itemLabel;
  if (count === 0) {
    if (emptyMessage) return emptyMessage;
    return filtering ? `No matching ${plural}` : `No ${plural}`;
  }
  const noun = count === 1 ? singular : plural;
  const qualifier = filtering ? `matching ${noun}` : noun;
  return paginated ? `${count} ${qualifier} on this page` : `${count} ${qualifier}`;
}
