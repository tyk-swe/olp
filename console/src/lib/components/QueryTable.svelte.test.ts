import { createRawSnippet, flushSync, type ComponentProps } from 'svelte';
import { expect, it } from 'vitest';
import { emptyCursorHistory } from '#lib/listing/pagination.js';
import { mountWithState } from '#test/mount.js';
import QueryTable from './QueryTable.svelte';

type Row = { id: string; name: string };

const row = createRawSnippet<[Row, number]>((item) => ({ render: () => `<td>${item().name}</td>` }));

function query(
  overrides: Partial<{ isPending: boolean; isError: boolean; isFetching: boolean; isPlaceholderData: boolean }> = {}
) {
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

it('auto-derives polite status text when filtering is configured, staying quiet on initial load and announcing clears', () => {
  const props = $state<ComponentProps<typeof QueryTable<Row>>>({
    query: query(),
    rows: [
      { id: 'a', name: 'Alpha' },
      { id: 'b', name: 'Beta' }
    ],
    key: (item: Row) => item.id,
    label: 'Things',
    loading: 'Loading things…',
    columns: ['Name'],
    emptyTitle: 'No matching things',
    filtering: false,
    itemLabel: ['thing', 'things'],
    statusPending: false,
    pages: { state: emptyCursorHistory(), next: null, label: 'Thing pages' },
    row
  });
  const { target } = mountWithState(QueryTable<Row>, props);
  const status = target.querySelector('p.sr-only[role="status"]');
  expect(status).not.toBeNull();
  expect(status?.getAttribute('aria-atomic')).toBe('true');
  // Quiet on initial unfiltered load.
  expect(status?.textContent).toBe('');

  // Applying a filter announces settled matching count.
  props.filtering = true;
  props.rows = [{ id: 'a', name: 'Alpha' }];
  flushSync();
  expect(status?.textContent).toBe('1 matching thing');

  // Paginated filtered results include "on this page".
  props.pages = { state: emptyCursorHistory(), next: 'cursor-2', label: 'Thing pages' };
  flushSync();
  expect(status?.textContent).toBe('1 matching thing on this page');

  // Zero-match state uses emptyTitle.
  props.rows = [];
  props.pages = { state: emptyCursorHistory(), next: null, label: 'Thing pages' };
  flushSync();
  expect(status?.textContent).toBe('No matching things');

  // Suppresses during statusPending, active fetch, or error.
  props.statusPending = true;
  flushSync();
  expect(status?.textContent).toBe('');

  props.statusPending = false;
  props.query = query({ isFetching: true });
  flushSync();
  expect(status?.textContent).toBe('');

  props.query = query({ isError: true });
  flushSync();
  expect(status?.textContent).toBe('');

  // Clearing filters announces the restored result count.
  props.query = query();
  props.filtering = false;
  props.rows = [
    { id: 'a', name: 'Alpha' },
    { id: 'b', name: 'Beta' }
  ];
  flushSync();
  expect(status?.textContent).toBe('2 things');
});

it('prefers explicit resultStatus override over auto-derived status', () => {
  const target = table({
    query: query(),
    rows: [{ id: 'a', name: 'Alpha' }],
    filtering: true,
    itemLabel: ['thing', 'things'],
    resultStatus: 'Custom domain status'
  });

  expect(target.querySelector('p.sr-only[role="status"]')?.textContent).toBe('Custom domain status');
});
