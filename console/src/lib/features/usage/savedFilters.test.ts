import { describe, expect, it, vi } from 'vitest';
import { readSavedFilters, saveFilters } from './savedFilters';

const firstSession = '123e4567-e89b-12d3-a456-426614174000';

function storage(keys: string[] = []) {
  return {
    length: keys.length,
    clear: vi.fn(),
    getItem: vi.fn<(key: string) => string | null>(() => null),
    key: vi.fn((index: number) => keys[index] ?? null),
    removeItem: vi.fn(),
    setItem: vi.fn<(key: string, value: string) => void>()
  } satisfies Storage;
}

describe('saved usage and history views', () => {
  it('ignores malformed, duplicate and oversized stored entries', () => {
    const store = storage();
    store.getItem.mockReturnValue(
      JSON.stringify([
        { name: '  Recent ', search: '?route=demo&cursor=next' },
        { name: 'Recent', search: '?route=other' },
        { name: '', search: '?route=empty' },
        { name: 'x'.repeat(61), search: '' },
        { name: 'Long query', search: 'x'.repeat(4097) },
        { name: 'Missing search' },
        null
      ])
    );

    expect(readSavedFilters(store, firstSession, 'history')).toEqual([{ name: 'Recent', search: '?route=demo' }]);
    store.getItem.mockReturnValue('{invalid');
    expect(readSavedFilters(store, firstSession, 'history')).toEqual([]);
    store.getItem.mockReturnValue('{}');
    expect(readSavedFilters(store, firstSession, 'history')).toEqual([]);
  });

  it('bounds the number of stored views', () => {
    const store = storage();
    const views = Array.from({ length: 21 }, (_, index) => ({ name: `View ${index}`, search: '' }));
    store.getItem.mockReturnValue(JSON.stringify(views));

    expect(readSavedFilters(store, firstSession, 'usage')).toHaveLength(20);
    expect(() => saveFilters(store, firstSession, 'usage', views)).toThrow('Keep at most 20 saved views per page.');
    expect(store.setItem).not.toHaveBeenCalled();
  });

  it.each([
    { session: 'unverified', name: 'View', search: '' },
    { session: firstSession, name: '  ', search: '' },
    { session: firstSession, name: 'x'.repeat(61), search: '' },
    { session: firstSession, name: 'View', search: 'x'.repeat(4097) }
  ])('does not save an invalid session or view', ({ session, name, search }) => {
    const store = storage();

    expect(() => saveFilters(store, session, 'usage', [{ name, search }])).toThrow();
    expect(store.setItem).not.toHaveBeenCalled();
  });
});
