import { ApiProblem, unwrapPage, type CursorPage, type Fetched } from '#lib/management/http.js';
import { COLLECTION_PAGE_SIZE } from '#lib/management/pageSizes.js';

const MAX_COLLECTED_ITEMS = 10_000;

export async function collectCursorPages<T>(load: (cursor?: string) => Promise<CursorPage<T>>): Promise<T[]> {
  const items: T[] = [];
  const seen = new Set<string>();
  let cursor: string | undefined;
  do {
    const page = await load(cursor);
    items.push(...page.items);
    if (items.length > MAX_COLLECTED_ITEMS) {
      throw new ApiProblem({
        type: 'urn:olp:problem:pagination-limit-exceeded',
        title: 'The control API collection exceeds the console safety limit',
        status: 502
      });
    }
    const next = page.nextCursor ?? undefined;
    if (!next) break;
    if (seen.has(next)) {
      throw new ApiProblem({
        type: 'urn:olp:problem:invalid-cursor-cycle',
        title: 'The control API returned a repeated pagination cursor',
        status: 502
      });
    }
    seen.add(next);
    cursor = next;
  } while (cursor);
  return items;
}

export function collectAll<T>(
  load: (query: { limit: number; cursor?: string }) => Promise<Fetched<{ items: T[]; next_cursor?: string | null }>>
): Promise<T[]> {
  return collectCursorPages(async (cursor) => unwrapPage(await load({ limit: COLLECTION_PAGE_SIZE, cursor })));
}
