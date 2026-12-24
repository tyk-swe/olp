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
