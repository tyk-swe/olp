import { createRawSnippet } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { mountWithState } from '#test/mount.js';
import { eventually } from '#test/eventually.js';
import Dialog from './Dialog.svelte';
import SecretDialog from './SecretDialog.svelte';

const contentWithCloseAction = createRawSnippet<[() => void]>((getClose) => ({
  render: () => '<button type="button" data-done>Done</button>',
  setup: (node) => {
    const close = () => getClose()();
    node.addEventListener('click', close);
    return () => node.removeEventListener('click', close);
  }
}));

describe('Dialog', () => {
  it('reports closing only after the exit animation has finished', async () => {
    const exit = Promise.withResolvers<void>();
    const onClose = vi.fn();
    const { target } = mountWithState(
      Dialog,
      { title: 'Leaving', children: contentWithCloseAction, onClose },
      { attach: true }
    );
    const dialog = target.querySelector('dialog')!;
    dialog.getAnimations = () => [{ finished: exit.promise } as never];

    target.querySelector<HTMLButtonElement>('[data-done]')!.click();

    expect(dialog.open).toBe(false);
    expect(onClose).not.toHaveBeenCalled();

    exit.resolve();
    await eventually(() => expect(onClose).toHaveBeenCalledOnce());
  });
});

describe('SecretDialog', () => {
  it('ignores backdrop clicks and closes via the provided action', () => {
    const onClose = vi.fn();
    const { target } = mountWithState(
      SecretDialog,
      { title: 'Copy this secret now.', description: 'Shown once.', onClose, children: contentWithCloseAction },
      { attach: true }
    );
    const dialog = target.querySelector('dialog');
    expect(dialog?.open).toBe(true);

    dialog?.click();
    expect(onClose).not.toHaveBeenCalled();

    target.querySelector<HTMLButtonElement>('[data-done]')?.click();
    expect(onClose).toHaveBeenCalledOnce();
  });
});
