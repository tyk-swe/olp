import { createRawSnippet, flushSync } from 'svelte';
import { expect, it } from 'vitest';
import { mountWithState } from '#test/mount.js';
import Advanced from './Advanced.svelte';

it('defers mounting children by default until opened', () => {
  const children = createRawSnippet(() => ({ render: () => '<p data-deferred-probe>Deferred content</p>' }));
  const { target } = mountWithState(Advanced, { label: 'More filters', children }, { attach: true });

  expect(target.querySelector('[data-deferred-probe]')).toBeNull();

  const details = target.querySelector<HTMLDetailsElement>('details')!;
  details.open = true;
  details.dispatchEvent(new Event('toggle'));
  flushSync();

  expect(target.querySelector('[data-deferred-probe]')?.textContent).toBe('Deferred content');
});
