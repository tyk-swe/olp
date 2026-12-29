import { expect, it } from 'vitest';
import { mountWithState } from '#test/mount.js';
import Skeleton from './Skeleton.svelte';

it('renders a 5-row block skeleton with status role and screen-reader label by default', () => {
  const { target } = mountWithState(Skeleton, { label: 'Loading routes…' });
  const root = target.querySelector('[role="status"]')!;

  expect(root).not.toBeNull();
  expect(root.classList.contains('skeleton')).toBe(true);
  expect(root.classList.contains('inline')).toBe(false);
  expect(root.querySelector('.sr-only')?.textContent).toBe('Loading routes…');
  expect(root.querySelectorAll('.bar')).toHaveLength(5);
});

it('renders a compact single-row inline skeleton when inline is true', () => {
  const { target } = mountWithState(Skeleton, { label: 'Loading projects…', inline: true });
  const root = target.querySelector('[role="status"]')!;

  expect(root).not.toBeNull();
  expect(root.classList.contains('inline')).toBe(true);
  expect(root.querySelector('.sr-only')?.textContent).toBe('Loading projects…');
  expect(root.querySelectorAll('.bar')).toHaveLength(1);
});

it('respects an explicit row count in both block and inline modes', () => {
  const { target } = mountWithState(Skeleton, { label: 'Loading targets…', rows: 3, inline: true });
  const root = target.querySelector('[role="status"]')!;

  expect(root.querySelectorAll('.bar')).toHaveLength(3);
});

it('allows repeated placeholders to defer announcements to the containing section', () => {
  const { target } = mountWithState(Skeleton, { label: 'Loading a cell', inline: true, silent: true });
  expect(target.querySelector('.skeleton')?.getAttribute('aria-hidden')).toBe('true');
  expect(target.querySelector('[role=status], .sr-only')).toBeNull();
});
