import { describe, expect, it, vi } from 'vitest';
import type { CursorPage, Fetched } from './http';
import { COLLECTION_PAGE_SIZE } from './pageSizes';
import { collectAll, collectCursorPages } from './pagination';

type Item = { id: string };
type Page = { items: Item[]; next_cursor?: string | null };
type CollectionQuery = { limit: number; cursor?: string };

const fetched = (data: Page): Fetched<Page> => ({ data, response: new Response(null, { status: 200 }) });

describe('collectCursorPages', () => {
  it('collects pages in order and stops on a null cursor', async () => {
    const first = { id: 'first' };
    const second = { id: 'second' };
    const load = vi
      .fn<(cursor?: string) => Promise<CursorPage<Item>>>()
      .mockResolvedValueOnce({ items: [first], nextCursor: 'next' })
      .mockResolvedValueOnce({ items: [second], nextCursor: null })
      .mockResolvedValueOnce({ items: [{ id: 'extra' }], nextCursor: null });

    expect(await collectCursorPages(load)).toEqual([first, second]);
    expect(load.mock.calls).toStrictEqual([[undefined], ['next']]);
  });

  it('rejects a repeated cursor', async () => {
    const load = vi
      .fn<(cursor?: string) => Promise<CursorPage<Item>>>()
      .mockImplementation(async (cursor) => ({ items: [{ id: cursor ?? 'first' }], nextCursor: 'next' }));

    await expect(collectCursorPages(load)).rejects.toMatchObject({
      problem: { type: 'urn:olp:problem:invalid-cursor-cycle', status: 502 }
    });
  });

  it('rejects a collection over the safety limit', async () => {
    const items = Array.from({ length: 10_001 }, (_, id) => ({ id: String(id) }));

    await expect(collectCursorPages(async () => ({ items, nextCursor: null }))).rejects.toMatchObject({
      problem: { type: 'urn:olp:problem:pagination-limit-exceeded', status: 502 }
    });
  });
});

describe('collectAll', () => {
  it('loads collection-sized API pages in cursor order', async () => {
    const first = { id: 'first' };
    const second = { id: 'second' };
    const load = vi
      .fn<(query: CollectionQuery) => Promise<Fetched<Page>>>()
      .mockResolvedValueOnce(fetched({ items: [first], next_cursor: 'next' }))
      .mockResolvedValueOnce(fetched({ items: [second], next_cursor: null }));

    expect(await collectAll(load)).toEqual([first, second]);
    expect(load.mock.calls).toStrictEqual([
      [{ limit: COLLECTION_PAGE_SIZE, cursor: undefined }],
      [{ limit: COLLECTION_PAGE_SIZE, cursor: 'next' }]
    ]);
  });
});
