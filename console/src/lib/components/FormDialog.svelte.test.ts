import { createRawSnippet, flushSync, type ComponentProps, type Snippet } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import type { Build } from '#lib/domain/plugins/api.js';
import PluginPermissionsDrawer from '#lib/features/plugins/builds/PluginPermissionsDrawer.svelte';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState } from '#test/mount.js';
import FormDialog from './FormDialog.svelte';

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

describe('FormDialog', () => {
  it('requires dirty and busy props in its TypeScript signature', () => {
    type Props = ComponentProps<typeof FormDialog>;
    type MissingDirtyAllowed = { title: string; busy: boolean; children: Snippet<[() => void]> } extends Props
      ? true
      : false;
    type MissingBusyAllowed = { title: string; dirty: boolean; children: Snippet<[() => void]> } extends Props
      ? true
      : false;

    const missingDirtyAllowed: MissingDirtyAllowed = false;
    const missingBusyAllowed: MissingBusyAllowed = false;
    expect(missingDirtyAllowed).toBe(false);
    expect(missingBusyAllowed).toBe(false);
  });

  it('blocks backdrop dismissal by default even when clean', () => {
    const onClose = vi.fn();
    const { target } = mountWithState(
      FormDialog,
      { title: 'Edit resource', dirty: false, busy: false, children: contentWithCloseAction, onClose },
      { attach: true }
    );
    const dialog = target.querySelector('dialog')!;

    dialog.click();
    flushSync();

    expect(dialog.open).toBe(true);
    expect(onClose).not.toHaveBeenCalled();

    target.querySelector<HTMLButtonElement>('button[aria-label="Close"]')!.click();
    flushSync();
    expect(dialog.open).toBe(false);
    expect(onClose).toHaveBeenCalledOnce();
  });

  it('prompts for discard confirmation on Close and Escape when dirty, and blocks backdrop click', () => {
    const onClose = vi.fn();
    const { target } = mountWithState(
      FormDialog,
      { title: 'Edit resource', dirty: true, busy: false, children: contentWithCloseAction, onClose },
      { attach: true }
    );
    const mainDialog = target.querySelector('dialog')!;

    // Backdrop click does nothing and does not open discard prompt
    mainDialog.click();
    flushSync();
    expect(target.querySelectorAll('dialog')).toHaveLength(1);
    expect(mainDialog.open).toBe(true);
    expect(onClose).not.toHaveBeenCalled();

    // Header Close button opens ConfirmDialog
    target.querySelector<HTMLButtonElement>('button[aria-label="Close"]')!.click();
    flushSync();
    expect(target.querySelectorAll('dialog')).toHaveLength(2);
    expect(target.textContent).toContain('Discard unsaved changes?');

    buttonByText(target, 'Cancel')!.click();
    flushSync();
    expect(target.querySelectorAll('dialog')).toHaveLength(1);
    expect(onClose).not.toHaveBeenCalled();

    // Escape opens ConfirmDialog and confirming closes the dialog
    const cancelEvent = new Event('cancel', { cancelable: true });
    mainDialog.dispatchEvent(cancelEvent);
    flushSync();
    expect(cancelEvent.defaultPrevented).toBe(true);
    expect(target.querySelectorAll('dialog')).toHaveLength(2);

    buttonByText(target, 'Discard changes')!.click();
    flushSync();
    expect(mainDialog.open).toBe(false);
    expect(onClose).toHaveBeenCalledOnce();
  });

  it('blocks Close and Escape while busy without showing a discard prompt', () => {
    const onClose = vi.fn();
    const { target } = mountWithState(
      FormDialog,
      { title: 'Saving resource', dirty: true, busy: true, children: contentWithCloseAction, onClose },
      { attach: true }
    );
    const mainDialog = target.querySelector('dialog')!;

    const cancelEvent = new Event('cancel', { cancelable: true });
    mainDialog.dispatchEvent(cancelEvent);
    flushSync();
    expect(cancelEvent.defaultPrevented).toBe(true);
    expect(target.querySelectorAll('dialog')).toHaveLength(1);

    target.querySelector<HTMLButtonElement>('[data-done]')!.click();
    flushSync();
    expect(mainDialog.open).toBe(true);
    expect(onClose).not.toHaveBeenCalled();
  });

  it('propagates dirty and busy state from nested forms via registerFormDialogGuard', async () => {
    const pendingSave = Promise.withResolvers<Response>();
    const build: Build = {
      id: 'build-1',
      etag: 'etag-1',
      state: 'approved',
      egress_mode: 'allowlist',
      allowed_origins: [],
      bundle_digest: 'sha256:abc',
      manifest: { name: 'demo-plugin', version: '1.0.0', providers: ['demo'], capabilities: [], permissions: {} }
    } as unknown as Build;
    serve(() => pendingSave.promise, ['configure']);

    const onClose = vi.fn();
    const { target } = mountWithState(
      PluginPermissionsDrawer,
      { build, onClose, refresh: async () => {} },
      { attach: true }
    );
    const dialog = target.querySelector('dialog')!;

    // Edit nested NetworkAccess form
    const publicRadio = target.querySelector<HTMLInputElement>('input[type="radio"][value="public_https"]')!;
    publicRadio.checked = true;
    publicRadio.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    // Backdrop click is blocked
    dialog.click();
    flushSync();
    expect(target.querySelectorAll('dialog')).toHaveLength(1);
    expect(onClose).not.toHaveBeenCalled();

    // Close button opens discard confirmation because nested NetworkAccess is dirty
    dialog.querySelector<HTMLButtonElement>('button[aria-label="Close"]')!.click();
    flushSync();
    expect(target.querySelectorAll('dialog')).toHaveLength(2);
    expect(target.textContent).toContain('Discard unsaved changes?');
    buttonByText(target, 'Cancel')!.click();
    flushSync();

    // Submitting sets busy via context, disabling Close and blocking Escape
    target.querySelector('form')!.requestSubmit();
    await eventually(() => expect(dialog.getAttribute('aria-busy')).toBe('true'));
    expect(dialog.querySelector<HTMLButtonElement>('button[aria-label="Close"]')!.disabled).toBe(true);

    const cancelEvent = new Event('cancel', { cancelable: true });
    dialog.dispatchEvent(cancelEvent);
    flushSync();
    expect(cancelEvent.defaultPrevented).toBe(true);

    // Resolving save clears dirty/busy and closes cleanly
    pendingSave.resolve(json({ ...build, egress_mode: 'public_https', etag: 'etag-2' }));
    await eventually(() => expect(onClose).toHaveBeenCalledOnce());
  });

  it('renders the required fields legend when requiredLegend is enabled and omits it by default', () => {
    const defaultMount = mountWithState(
      FormDialog,
      { title: 'Edit resource', dirty: false, busy: false, children: contentWithCloseAction },
      { attach: true }
    );
    expect(defaultMount.target.querySelector('.form-required-legend')).toBeNull();

    const legendMount = mountWithState(
      FormDialog,
      { title: 'Create sink', dirty: false, busy: false, requiredLegend: true, children: contentWithCloseAction },
      { attach: true }
    );
    const legend = legendMount.target.querySelector('.form-required-legend');
    expect(legend?.textContent?.replace(/\s+/g, ' ').trim()).toBe('Fields marked with * are required.');
  });
});
