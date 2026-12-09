import { createRawSnippet } from 'svelte';
import { expect, it, vi } from 'vitest';
import { mountWithState } from '#test/mount.js';
import Button from './Button.svelte';

const children = createRawSnippet(() => ({ render: () => '<span>Save</span>' }));

it('a busy button is disabled, announces it is busy and ignores clicks', () => {
  const onclick = vi.fn();
  const { target } = mountWithState(Button, { busy: true, onclick, children });
  const button = target.querySelector('button')!;

  button.click();

  expect(button.disabled).toBe(true);
  expect(button.getAttribute('aria-busy')).toBe('true');
  expect(button.type).toBe('button');
  expect(onclick).not.toHaveBeenCalled();
});

it('an idle button runs its handler', () => {
  const onclick = vi.fn();
  const { target } = mountWithState(Button, { onclick, children });
  const button = target.querySelector('button')!;

  button.click();

  expect(button.hasAttribute('aria-busy')).toBe(false);
  expect(onclick).toHaveBeenCalledOnce();
});
