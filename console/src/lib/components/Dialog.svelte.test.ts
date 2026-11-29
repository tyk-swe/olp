import { createRawSnippet } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { mountWithState } from '#test/mount.js';
import { eventually } from '#test/eventually.js';
import Dialog from './Dialog.svelte';
import SecretDialog from './SecretDialog.svelte';

const contentWithAutofocus = createRawSnippet<[() => void]>(() => ({
  render: () => '<input id="dialog-input" data-autofocus />'
}));

const contentWithCloseAction = createRawSnippet<[() => void]>((getClose) => ({
  render: () => '<button type="button" data-done>Done</button>',
  setup: (node) => {
    const close = () => getClose()();
    node.addEventListener('click', close);
    return () => node.removeEventListener('click', close);
  }
}));

describe('Dialog', () => {
  it('renders title and description, focuses autofocus control, and restores opener focus', async () => {
    const opener = document.createElement('button');
    document.body.append(opener);
    opener.focus();
    const { target, unmount } = mountWithState(
      Dialog,
      {
        title: 'Confirm action',
        description: 'Review before continuing.',
        children: contentWithAutofocus
      },
      { attach: true }
    );

    const dialog = target.querySelector('dialog');
    expect(dialog?.open).toBe(true);
    expect(dialog?.getAttribute('aria-labelledby')).toBeTruthy();
    expect(dialog?.getAttribute('aria-describedby')).toBeTruthy();
    expect(document.activeElement).toBe(target.querySelector('#dialog-input'));
    expect(document.documentElement.classList.contains('dialog-open')).toBe(
      true
    );

    await unmount();
    expect(document.documentElement.classList.contains('dialog-open')).toBe(
      false
    );
    expect(document.activeElement).toBe(opener);
    opener.remove();
  });

  it('keeps html.dialog-open locked while another Dialog remains open and unlocks when the last unmounts', async () => {
    const first = mountWithState(
      Dialog,
      { title: 'First', children: contentWithAutofocus },
      { attach: true }
    );
    const second = mountWithState(
      Dialog,
      { title: 'Second', children: contentWithAutofocus },
      { attach: true }
    );
    expect(document.documentElement.classList.contains('dialog-open')).toBe(
      true
    );

    await second.unmount();
    expect(document.documentElement.classList.contains('dialog-open')).toBe(
      true
    );

    await first.unmount();
    expect(document.documentElement.classList.contains('dialog-open')).toBe(
      false
    );
  });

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

  it('dismisses on backdrop click by default and ignores backdrop click when dismissOnBackdrop is false', () => {
    const onCloseDefault = vi.fn();
    const dismissible = mountWithState(
      Dialog,
      {
        title: 'Dismissible',
        onClose: onCloseDefault,
        children: contentWithAutofocus
      },
      { attach: true }
    );
    dismissible.target.querySelector('dialog')?.click();
    expect(onCloseDefault).toHaveBeenCalledOnce();

    const onCloseLocked = vi.fn();
    const locked = mountWithState(
      Dialog,
      {
        title: 'Locked',
        dismissOnBackdrop: false,
        onClose: onCloseLocked,
        children: contentWithAutofocus
      },
      { attach: true }
    );
    const lockedDialog = locked.target.querySelector('dialog');
    lockedDialog?.click();
    expect(onCloseLocked).not.toHaveBeenCalled();
    expect(lockedDialog?.open).toBe(true);
  });

  it('blocks close button, backdrop click and cancel event when canClose returns false', () => {
    const onClose = vi.fn();
    const { target } = mountWithState(
      Dialog,
      {
        title: 'Protected',
        canClose: () => false,
        onClose,
        children: contentWithAutofocus
      },
      { attach: true }
    );
    const dialog = target.querySelector('dialog');
    target
      .querySelector<HTMLButtonElement>('button[aria-label="Close"]')
      ?.click();
    dialog?.click();
    const cancel = new Event('cancel', { cancelable: true });
    dialog?.dispatchEvent(cancel);

    expect(cancel.defaultPrevented).toBe(true);
    expect(onClose).not.toHaveBeenCalled();
    expect(dialog?.open).toBe(true);
  });
});

describe('SecretDialog', () => {
  it('composes Dialog without backdrop dismissal and closes via snippet action', async () => {
    const onClose = vi.fn();
    const { target, unmount } = mountWithState(
      SecretDialog,
      {
        title: 'Copy this secret now.',
        description: 'Shown once.',
        onClose,
        children: contentWithCloseAction
      },
      { attach: true }
    );
    const dialog = target.querySelector('dialog');
    expect(dialog?.classList.contains('dialog')).toBe(true);
    expect(document.documentElement.classList.contains('dialog-open')).toBe(
      true
    );

    dialog?.click();
    expect(onClose).not.toHaveBeenCalled();

    target.querySelector<HTMLButtonElement>('[data-done]')?.click();
    expect(onClose).toHaveBeenCalledOnce();

    await unmount();
    expect(document.documentElement.classList.contains('dialog-open')).toBe(
      false
    );
  });
});
