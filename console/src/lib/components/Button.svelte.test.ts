import { createRawSnippet } from 'svelte';
import { expect, it, vi } from 'vitest';
import { mountWithState } from '#test/mount.js';
import Button from './Button.svelte';

const children = createRawSnippet(() => ({ render: () => '<span>Save</span>' }));

it('an idle button runs its handler', () => {
  const onclick = vi.fn();
  const { target } = mountWithState(Button, { onclick, children });
  const button = target.querySelector('button')!;

  button.click();

  expect(button.hasAttribute('aria-busy')).toBe(false);
  expect(onclick).toHaveBeenCalledOnce();
});
