import { createRawSnippet, type ComponentProps } from 'svelte';
import { expect, it } from 'vitest';
import { emptyCursorHistory } from '#lib/listing/pagination.js';
import { clickButton, mountWithState } from '#test/mount.js';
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

  expect([...target.querySelectorAll('th')].map((cell) => cell.textContent)).toEqual(['Name', 'Count', 'Actions']);
  expect(target.querySelector('th:nth-child(2)')?.classList.contains('num')).toBe(true);
  expect(target.querySelector('th:last-child > .sr-only')?.textContent).toBe('Actions');
  expect([...target.querySelectorAll('tbody td')].map((cell) => cell.textContent)).toEqual(['Alpha', 'Beta']);
});

it('shows the empty state instead of a table when nothing is listed', () => {
  const target = render([]);

  expect(target.querySelector('table')).toBeNull();
  expect(target.querySelector('h2')?.textContent).toBe('No things yet');
  expect(target.textContent).toContain('Create one first.');
});

it('moves to the next page and holds Next while a placeholder page is shown', () => {
  const state = emptyCursorHistory();
  const target = render([{ id: 'a', name: 'Alpha' }], state, 'cursor-2');

  clickButton(target, 'Next');

  expect(state.cursor).toBe('cursor-2');
  const held = render([{ id: 'a', name: 'Alpha' }], emptyCursorHistory(), 'cursor-2', true);
  expect(held.querySelector<HTMLButtonElement>('nav button:last-child')?.disabled).toBe(true);
});

it('keeps Previous after a later page fails only when the list asks for it', () => {
  const failed = (keepOnError: boolean) => {
    const state = { cursor: 'cursor-2', history: [undefined] };
    const pages = { state, next: null, label: 'Thing pages', keepOnError };
    return { state, target: table({ query: query({ isError: true }), rows: undefined, pages }) };
  };

  expect(failed(false).target.querySelector('nav')).toBeNull();
  const kept = failed(true);
  expect(kept.target.querySelector('table')).toBeNull();
  clickButton(kept.target, 'Previous');
  expect(kept.state.cursor).toBeUndefined();
});

it('marks the table busy without announcing an update when only busy is set', () => {
  const target = table({ rows: [{ id: 'a', name: 'Alpha' }], busy: true, updating: false });

  expect(target.querySelector('[aria-busy="true"]')).not.toBeNull();
  expect(target.textContent).not.toContain('Updating…');
});
