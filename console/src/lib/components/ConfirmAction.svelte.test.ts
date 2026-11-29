import { flushSync } from 'svelte';
import { expect, it, onTestFinished, vi } from 'vitest';
import { findButton, mountWithState } from '#test/mount.js';
import ConfirmAction from './ConfirmAction.svelte';

it('runs the confirmed action while the dialog is still closing', () => {
  const unfinished = () => [{ finished: new Promise(() => {}) }];
  Object.defineProperty(HTMLDialogElement.prototype, 'getAnimations', {
    configurable: true,
    value: unfinished
  });
  onTestFinished(() => {
    Reflect.deleteProperty(HTMLDialogElement.prototype, 'getAnimations');
  });
  const run = vi.fn(() => Promise.resolve());
  const { target } = mountWithState(
    ConfirmAction,
    { label: 'Delete slot', description: 'Remove it', identity: 'slot', run },
    { attach: true }
  );

  findButton(target, 'Delete slot')!.click();
  flushSync();
  findButton(target, 'Confirm delete slot')!.click();

  expect(run).toHaveBeenCalledOnce();
});
