import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import {
  clickButton,
  findControl,
  mountWithState,
  reportedError,
  setFieldValue,
  submitForm
} from '#test/mount.js';
import ReauthenticateDialog from './ReauthenticateDialog.svelte';

describe('ReauthenticateDialog', () => {
  it('locks document scroll while open and releases it on unmount', async () => {
    const { target, unmount } = mountWithState(
      ReauthenticateDialog,
      {
        description: 'Verify to continue.',
        onConfirm: vi.fn(),
        onCancel: vi.fn()
      },
      { attach: true }
    );
    const password = findControl(target, 'Current password');

    expect(document.documentElement.classList.contains('dialog-open')).toBe(
      true
    );
    expect(target.querySelector('.eyebrow')?.textContent?.trim()).toBe(
      'Security'
    );
    expect(document.activeElement).toBe(password);

    await unmount();
    expect(document.documentElement.classList.contains('dialog-open')).toBe(
      false
    );
  });

  it('requires a password, submits it, and clears it after confirmation', async () => {
    const onConfirm = vi.fn(async () => undefined);
    const { target } = mountWithState(
      ReauthenticateDialog,
      {
        description: 'Verify to continue.',
        onConfirm,
        onCancel: vi.fn()
      },
      { attach: true }
    );
    const password = findControl(target, 'Current password');

    submitForm(target);
    expect(onConfirm).not.toHaveBeenCalled();
    expect(reportedError(password)).toBe('Enter your current password.');

    setFieldValue(password, 'correct-horse-battery');
    submitForm(target);
    await Promise.resolve();
    flushSync();

    expect(onConfirm).toHaveBeenCalledWith('correct-horse-battery');
    expect(password.value).toBe('');
  });

  it('ignores backdrop clicks, blocks dismissal while busy, and cancels when idle', () => {
    const onCancelBusy = vi.fn();
    const busyMounted = mountWithState(
      ReauthenticateDialog,
      {
        description: 'Verifying.',
        busy: true,
        onConfirm: vi.fn(),
        onCancel: onCancelBusy
      },
      { attach: true }
    );
    const busyDialog = busyMounted.target.querySelector('dialog');
    const cancelEvent = new Event('cancel', { cancelable: true });
    busyDialog?.dispatchEvent(cancelEvent);
    busyDialog?.click();
    busyMounted.target
      .querySelector<HTMLButtonElement>('button[aria-label="Close"]')
      ?.click();

    expect(cancelEvent.defaultPrevented).toBe(true);
    expect(onCancelBusy).not.toHaveBeenCalled();
    expect(busyDialog?.getAttribute('aria-busy')).toBe('true');

    const onCancelIdle = vi.fn();
    const onOidc = vi.fn();
    const idleMounted = mountWithState(
      ReauthenticateDialog,
      {
        description: 'Verify to continue.',
        onConfirm: vi.fn(),
        onOidc,
        onCancel: onCancelIdle
      },
      { attach: true }
    );
    idleMounted.target.querySelector('dialog')?.click();
    expect(onCancelIdle).not.toHaveBeenCalled();

    clickButton(idleMounted.target, 'Verify with single sign-on');
    expect(onOidc).toHaveBeenCalledOnce();

    clickButton(idleMounted.target, 'Cancel');
    expect(onCancelIdle).toHaveBeenCalledOnce();
  });
});
