import { createRawSnippet, type ComponentProps } from 'svelte';
import { expect, it } from 'vitest';
import { emptyCursorHistory } from '#lib/listing/pagination.js';
import { mountWithState } from '#test/mount.js';
import QueryTable from './QueryTable.svelte';

type Row = { id: string; name: string };

const row = createRawSnippet<[Row, number]>((item) => ({ render: () => `<td>${item().name}</td>` }));

function query(overrides: Partial<{ isPending: boolean; isError: boolean; isPlaceholderData: boolean }> = {}) {
  return {
    isPending: false,
    isError: false,
    isFetching: false,
    isPlaceholderData: false,
    error: null,
    refetch: () => Promise.resolve(),
    ...overrides
  };
}

function table(overrides: Partial<ComponentProps<typeof QueryTable<Row>>> = {}) {
  return mountWithState(QueryTable<Row>, {
    query: query(),
    rows: [],
    key: (item: Row) => item.id,
    label: 'Things',
    loading: 'Loading things…',
    columns: ['Name', { label: 'Count', num: true }, { label: 'Actions', hidden: true }],
    emptyTitle: 'No things yet',
    emptyText: 'Create one first.',
    pages: { state: emptyCursorHistory(), next: null, label: 'Thing pages' },
    row,
    ...overrides
  }).target;
}

function render(rows: Row[], state = emptyCursorHistory(), next: string | null = null, placeholder = false) {
  return table({
    query: query({ isPlaceholderData: placeholder }),
    rows,
    pages: { state, next, label: 'Thing pages' }
  });
}

it('lists each row under the column headings', () => {
  const target = render([
    { id: 'a', name: 'Alpha' },
    { id: 'b', name: 'Beta' }
  ]);

  expect(target.querySelector('table > caption.sr-only')?.textContent).toBe('Things');
  expect([...target.querySelectorAll('th')].map((cell) => cell.textContent)).toEqual(['Name', 'Count', 'Actions']);
  expect([...target.querySelectorAll('th')].every((cell) => cell.getAttribute('scope') === 'col')).toBe(true);
  expect(target.querySelector('th:nth-child(2)')?.classList.contains('num')).toBe(true);
  expect(target.querySelector('th:last-child > .sr-only')?.textContent).toBe('Actions');
  expect([...target.querySelectorAll('tbody td')].map((cell) => cell.textContent)).toEqual(['Alpha', 'Beta']);
});

it('uses an explicit caption when provided', () => {
  const target = table({ rows: [{ id: 'a', name: 'Alpha' }], caption: 'Configured things' });

  expect(target.querySelector('table > caption.sr-only')?.textContent).toBe('Configured things');
});
