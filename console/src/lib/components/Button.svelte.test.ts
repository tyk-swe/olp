import { createRawSnippet, flushSync } from 'svelte';
import { expect, it, vi } from 'vitest';
import { accessibleName, visibleLabel } from '#test/a11y.js';
import { mountWithState } from '#test/mount.js';
import Button from './Button.svelte';

const children = createRawSnippet(() => ({ render: () => '<span>Save</span>' }));

it('an idle button runs its handler', () => {
  const onclick = vi.fn();
  const { target } = mountWithState(Button, { onclick, children });
  const button = target.querySelector('button')!;

  button.click();

  expect(button.hasAttribute('aria-busy')).toBe(false);
  expect(button.hasAttribute('aria-disabled')).toBe(false);
  expect(onclick).toHaveBeenCalledOnce();
});

it('a busy button retains focus, exposes aria-disabled and aria-busy, and ignores click and keyboard activations until busy clears', () => {
  const onclick = vi.fn();
  const onkeydown = vi.fn();
  const props = $state({ busy: true, onclick, onkeydown, children });
  const { target } = mountWithState(Button, props, { attach: true });
  const button = target.querySelector('button')!;

  button.focus();
  expect(document.activeElement).toBe(button);
  expect(button.disabled).toBe(false);
  expect(button.getAttribute('aria-disabled')).toBe('true');
  expect(button.getAttribute('aria-busy')).toBe('true');

  button.click();
  const enterEvent = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true });
  button.dispatchEvent(enterEvent);
  const spaceEvent = new KeyboardEvent('keydown', { key: ' ', bubbles: true, cancelable: true });
  button.dispatchEvent(spaceEvent);

  expect(document.activeElement).toBe(button);
  expect(onclick).not.toHaveBeenCalled();
  expect(onkeydown).not.toHaveBeenCalled();
  expect(enterEvent.defaultPrevented).toBe(true);
  expect(spaceEvent.defaultPrevented).toBe(true);

  props.busy = false;
  flushSync();

  expect(button.hasAttribute('aria-disabled')).toBe(false);
  expect(button.hasAttribute('aria-busy')).toBe(false);

  button.click();
  expect(onclick).toHaveBeenCalledOnce();
});

it('a busy submit button blocks form submission while staying focusable', () => {
  const onsubmit = vi.fn((event: SubmitEvent) => event.preventDefault());
  const form = document.createElement('form');
  form.addEventListener('submit', onsubmit);
  document.body.append(form);

  const props = $state({ type: 'submit' as const, busy: true, children });
  const { target } = mountWithState(Button, props);
  form.append(target);
  const button = form.querySelector('button')!;

  button.focus();
  button.click();

  expect(document.activeElement).toBe(button);
  expect(onsubmit).not.toHaveBeenCalled();

  props.busy = false;
  flushSync();

  button.click();
  expect(onsubmit).toHaveBeenCalledOnce();
  form.remove();
});

it('omits .sr-only when srContext is absent or blank and appends a leading-space .sr-only span when provided', () => {
  const props = $state<{ srContext?: string; children: typeof children }>({ children });
  const { target } = mountWithState(Button, props);
  const button = target.querySelector('button')!;

  expect(button.querySelector('.sr-only')).toBeNull();
  expect(visibleLabel(button)).toBe('Save');
  expect(accessibleName(button)).toBe('Save');

  props.srContext = '   ';
  flushSync();
  expect(button.querySelector('.sr-only')).toBeNull();

  props.srContext = 'production-events';
  flushSync();
  const srOnly = button.querySelector('.sr-only');
  expect(srOnly).not.toBeNull();
  expect(srOnly?.textContent).toBe(' production-events');
  expect(visibleLabel(button)).toBe('Save');
  expect(accessibleName(button)).toBe('Save production-events');
});

it('lets aria-label override child text including srContext in the accessibility tree', () => {
  const { target } = mountWithState(Button, { 'aria-label': 'Explicit label', srContext: 'ignored suffix', children });
  const button = target.querySelector('button')!;

  expect(button.getAttribute('aria-label')).toBe('Explicit label');
  expect(accessibleName(button)).toBe('Explicit label');
});
