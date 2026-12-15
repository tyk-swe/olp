import { flushSync, mount, unmount } from 'svelte';
import { expect, it, onTestFinished, vi } from 'vitest';
import ApiKeyTable from './ApiKeyTable.svelte';
import { apiKey } from './test/fixtures';

const active = apiKey({ id: 'active-id', lookup_id: 'active-lookup', name: 'Active' });
const paused = apiKey({
  id: 'paused-id',
  lookup_id: 'paused-lookup',
  name: 'Paused',
  paused_at: '2025-01-01T01:00:00Z'
});

function button(row: Element, label: string) {
  return [...row.querySelectorAll('button')].find((candidate) => candidate.textContent?.trim() === label);
}

it('marks paused keys and offers the matching pause or resume action', () => {
  const target = document.createElement('div');
  const onPause = vi.fn();
  const onResume = vi.fn();
  const component = mount(ApiKeyTable, {
    target,
    props: {
      items: [active, paused],
      canManage: true,
      limitsEnforced: true,
      busy: false,
      busyKey: '',
      onRotate: vi.fn(),
      onPause,
      onResume,
      onRevoke: vi.fn()
    }
  });
  onTestFinished(() => unmount(component));
  flushSync();
  const [activeRow, pausedRow] = target.querySelectorAll('tbody tr');
  expect(activeRow.querySelector('.badge')?.textContent?.trim()).toBe('Active');
  expect(pausedRow.querySelector('.badge')?.textContent?.trim()).toBe('Paused');
  expect(button(activeRow, 'Resume')).toBeUndefined();
  expect(button(pausedRow, 'Pause')).toBeUndefined();
  button(activeRow, 'Pause')?.click();
  button(pausedRow, 'Resume')?.click();
  flushSync();
  expect(onPause).toHaveBeenCalledExactlyOnceWith(active);
  expect(onResume).toHaveBeenCalledExactlyOnceWith(paused);
});
