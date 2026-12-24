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

it('omits the sr-only result status live region when resultStatus is not provided', () => {
  const target = table({ rows: [{ id: 'a', name: 'Alpha' }] });

  expect(target.querySelector('p.sr-only[role="status"]')).toBeNull();
});

it('renders a persistent sr-only status region for resultStatus and suppresses it while pending or updating', () => {
  const pendingTarget = table({
    query: query({ isPending: true }),
    rows: undefined,
    resultStatus: '2 matching things'
  });
  const pendingStatus = pendingTarget.querySelector('p.sr-only[role="status"]');
  expect(pendingStatus).not.toBeNull();
  expect(pendingStatus?.getAttribute('aria-atomic')).toBe('true');
  expect(pendingStatus?.textContent).toBe('');

  const placeholderTarget = table({
    query: query({ isPlaceholderData: true }),
    rows: [{ id: 'a', name: 'Alpha' }],
    resultStatus: '1 matching thing'
  });
  expect(placeholderTarget.querySelector('p.sr-only[role="status"]')?.textContent).toBe('');

  const settledTarget = table({ query: query(), rows: [{ id: 'a', name: 'Alpha' }], resultStatus: '1 matching thing' });
  expect(settledTarget.querySelector('p.sr-only[role="status"]')?.textContent).toBe('1 matching thing');
});
