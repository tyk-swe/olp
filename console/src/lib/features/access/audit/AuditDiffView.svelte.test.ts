import { expect, it } from 'vitest';
import { mountWithState } from '#test/mount.js';
import AuditDiffView from './AuditDiffView.svelte';

it('exposes change status and before/after values without relying on color', () => {
  const { target } = mountWithState(AuditDiffView, {
    before: { enabled: false, name: 'Old', owner: null },
    after: { enabled: false, name: 'New', region: 'EU' }
  });
  const table = target.querySelector('table')!;
  expect(table.querySelector('caption')?.textContent).toBe('Audit field changes');
  expect([...table.querySelectorAll('th[scope=col]')].map((cell) => cell.textContent)).toEqual([
    'Field',
    'Change',
    'Before',
    'After'
  ]);
  expect(
    [...table.querySelectorAll('tbody tr')].map((row) => [
      row.querySelector('th[scope=row]')?.textContent,
      row.querySelector('.badge')?.textContent,
      ...[...row.querySelectorAll('pre')].map((cell) => cell.textContent)
    ])
  ).toEqual([
    ['enabled', 'Unchanged', 'false', 'false'],
    ['name', 'Changed', '- Old', '+ New'],
    ['owner', 'Removed', '- null', '—'],
    ['region', 'Added', '—', '+ EU']
  ]);
});

it('omits the table when there are no structured fields', () => {
  const { target } = mountWithState(AuditDiffView, { before: null, after: {} });
  expect(target.textContent).toContain('No structured field changes recorded.');
  expect(target.querySelector('table')).toBeNull();
});
