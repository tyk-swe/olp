import { createRawSnippet, flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { mountWithState } from '#test/mount.js';
import { eventually } from '#test/eventually.js';
import Dialog from './Dialog.svelte';
import Menu from './Menu.svelte';
import SecretDialog from './SecretDialog.svelte';

const contentWithCloseAction = createRawSnippet<[() => void]>((getClose) => ({
  render: () => '<button type="button" data-done>Done</button>',
  setup: (node) => {
    const close = () => getClose()();
    node.addEventListener('click', close);
    return () => node.removeEventListener('click', close);
  }
}));

function buttonByText(root: ParentNode, text: string): HTMLButtonElement | undefined {
  return Array.from(root.querySelectorAll('button')).find((button) => button.textContent?.trim() === text);
}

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

  it('closes an unmodified dialog immediately without prompting', () => {
    const onClose = vi.fn();
    const { target } = mountWithState(
      Dialog,
      { title: 'Inspect', dirty: false, children: contentWithCloseAction, onClose },
      { attach: true }
    );

    target.querySelector<HTMLButtonElement>('button[aria-label="Close"]')!.click();

    expect(target.querySelectorAll('dialog')).toHaveLength(1);
    expect(onClose).toHaveBeenCalledOnce();
  });

  it('prompts with ConfirmDialog on close button, Escape, and backdrop click when dirty', () => {
    const onClose = vi.fn();
    const { target } = mountWithState(
      Dialog,
      { title: 'Edit policy', dirty: true, children: contentWithCloseAction, onClose },
      { attach: true }
    );
    const mainDialog = target.querySelector('dialog')!;

    // 1. Header close button opens ConfirmDialog; Cancel keeps dialog open
    target.querySelector<HTMLButtonElement>('button[aria-label="Close"]')!.click();
    flushSync();
    expect(target.querySelectorAll('dialog')).toHaveLength(2);
    expect(target.textContent).toContain('Discard unsaved changes?');
    expect(onClose).not.toHaveBeenCalled();
    expect(buttonByText(target, 'Cancel')?.hasAttribute('data-autofocus')).toBe(true);

    buttonByText(target, 'Cancel')!.click();
    flushSync();
    expect(target.querySelectorAll('dialog')).toHaveLength(1);
    expect(mainDialog.open).toBe(true);
    expect(onClose).not.toHaveBeenCalled();

    // 2. Escape (cancel event) opens ConfirmDialog; Cancel keeps dialog open
    const cancelEvent = new Event('cancel', { cancelable: true });
    mainDialog.dispatchEvent(cancelEvent);
    flushSync();
    expect(cancelEvent.defaultPrevented).toBe(true);
    expect(target.querySelectorAll('dialog')).toHaveLength(2);

    buttonByText(target, 'Cancel')!.click();
    flushSync();
    expect(target.querySelectorAll('dialog')).toHaveLength(1);
    expect(onClose).not.toHaveBeenCalled();

    // 3. Backdrop click opens ConfirmDialog; confirming closes parent dialog
    mainDialog.click();
    flushSync();
    expect(target.querySelectorAll('dialog')).toHaveLength(2);

    buttonByText(target, 'Discard changes')!.click();
    flushSync();
    expect(mainDialog.open).toBe(false);
    expect(onClose).toHaveBeenCalledOnce();
  });

  it('blocks backdrop clicks, Escape, and close while busy without showing a discard prompt', () => {
    const onClose = vi.fn();
    const { target } = mountWithState(
      Dialog,
      { title: 'Saving policy', busy: true, dirty: true, children: contentWithCloseAction, onClose },
      { attach: true }
    );
    const mainDialog = target.querySelector('dialog')!;

    mainDialog.click();
    flushSync();
    expect(target.querySelectorAll('dialog')).toHaveLength(1);
    expect(mainDialog.open).toBe(true);

    const cancelEvent = new Event('cancel', { cancelable: true });
    mainDialog.dispatchEvent(cancelEvent);
    flushSync();
    expect(cancelEvent.defaultPrevented).toBe(true);
    expect(target.querySelectorAll('dialog')).toHaveLength(1);

    target.querySelector<HTMLButtonElement>('[data-done]')!.click();
    flushSync();
    expect(target.querySelectorAll('dialog')).toHaveLength(1);
    expect(mainDialog.open).toBe(true);
    expect(onClose).not.toHaveBeenCalled();
  });

  it('preserves custom canClose rules', () => {
    const onClose = vi.fn();
    const canClose = vi.fn(() => false);
    const { target } = mountWithState(
      Dialog,
      { title: 'Guarded', canClose, children: contentWithCloseAction, onClose },
      { attach: true }
    );

    target.querySelector<HTMLButtonElement>('[data-done]')!.click();

    expect(canClose).toHaveBeenCalledOnce();
    expect(onClose).not.toHaveBeenCalled();
  });

  it('restores focus to the visible Menu trigger button when opened from a Menu item', async () => {
    let dialogMount: ReturnType<typeof mountWithState> | undefined;
    const menuItems = createRawSnippet(() => ({
      render: () => '<button type="button" data-open-dialog>Change access</button>',
      setup: (node) => {
        const openDialog = () => {
          dialogMount = mountWithState(
            Dialog,
            {
              title: 'Change access',
              children: contentWithCloseAction,
              onClose: () => {
                void dialogMount?.unmount();
              }
            },
            { attach: true }
          );
        };
        node.addEventListener('click', openDialog);
        return () => node.removeEventListener('click', openDialog);
      }
    }));

    const { target } = mountWithState(Menu, { label: 'Actions for Ada', children: menuItems }, { attach: true });
    const trigger = target.querySelector<HTMLButtonElement>('button[popovertarget]')!;
    const popover = target.querySelector<HTMLDivElement>('[popover="auto"]')!;
    const item = target.querySelector<HTMLButtonElement>('[data-open-dialog]')!;

    expect(popover.getAttribute('role')).toBe('group');
    expect(popover.getAttribute('aria-label')).toBe('Actions for Ada');

    popover.showPopover();
    item.focus();
    expect(document.activeElement).toBe(item);

    item.click();
    flushSync();

    expect(dialogMount).toBeDefined();
    dialogMount!.target.querySelector<HTMLButtonElement>('[data-done]')!.click();
    await eventually(() => expect(document.activeElement).toBe(trigger));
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
