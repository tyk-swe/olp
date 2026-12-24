import { afterEach, expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { mountWithState } from '#test/mount.js';
import Toaster from './Toaster.svelte';
import {
  createToastQueue,
  notify,
  TOAST_DISMISS_ONLY_STORAGE_KEY,
  toasts,
  type ToastStorage
} from './toasts.svelte.js';

function memoryStorage(initial: Record<string, string> = {}): ToastStorage {
  const entries = new Map(Object.entries(initial));
  return {
    getItem: (key) => entries.get(key) ?? null,
    setItem: (key, value) => {
      entries.set(key, value);
    },
    removeItem: (key) => {
      entries.delete(key);
    }
  };
}

afterEach(() => {
  toasts.clear();
  toasts.setDismissOnly(false);
  localStorage.removeItem(TOAST_DISMISS_ONLY_STORAGE_KEY);
  vi.useRealTimers();
});

it('mounts separate polite and assertive live regions with no outer status role', () => {
  const { target } = mountWithState(Toaster);

  const toaster = target.querySelector<HTMLElement>('.toaster');
  expect(toaster?.getAttribute('role')).toBeNull();
  expect(toaster?.getAttribute('aria-live')).toBeNull();

  const assertiveRegion = target.querySelector<HTMLElement>('.toast-region[role="alert"]');
  const politeRegion = target.querySelector<HTMLElement>('.toast-region[aria-live="polite"]');
  expect(assertiveRegion).not.toBeNull();
  expect(assertiveRegion?.getAttribute('aria-atomic')).toBe('false');
  expect(politeRegion).not.toBeNull();
  expect(politeRegion?.getAttribute('role')).toBeNull();
  expect(politeRegion?.getAttribute('aria-atomic')).toBe('false');

  notify('Saved settings', 'success');
  notify('Copied key', 'info');
  notify('Rate limit near', 'warning');
  notify('Request failed', 'danger');
  flushSync();

  expect(politeRegion?.textContent).toContain('Saved settings');
  expect(politeRegion?.textContent).toContain('Copied key');
  expect(politeRegion?.textContent).not.toContain('Rate limit near');
  expect(politeRegion?.textContent).not.toContain('Request failed');

  expect(assertiveRegion?.textContent).toContain('Rate limit near');
  expect(assertiveRegion?.textContent).toContain('Request failed');
  expect(assertiveRegion?.textContent).not.toContain('Saved settings');
  expect(assertiveRegion?.textContent).not.toContain('Copied key');
});

it('keeps warning and danger toasts open until explicitly dismissed', () => {
  vi.useFakeTimers();
  const { target } = mountWithState(Toaster);

  notify('Rate limit near', 'warning');
  notify('Save failed', 'danger');
  flushSync();

  vi.advanceTimersByTime(60_000);
  flushSync();
  expect(toasts.items).toHaveLength(2);

  const buttons = target.querySelectorAll<HTMLButtonElement>('button[aria-label="Dismiss"]');
  buttons[0]?.click();
  flushSync();
  expect(toasts.items).toHaveLength(1);
  expect(toasts.items[0]?.tone).toBe('danger');
});

it('pauses auto-dismiss on pointer hover for status toasts', () => {
  vi.useFakeTimers();
  const { target } = mountWithState(Toaster);

  notify('Changes synced', 'info');
  flushSync();

  const toast = target.querySelector<HTMLElement>('.toast');
  expect(toast?.classList.contains('info')).toBe(true);
  expect(target.textContent).toContain('Changes synced');

  vi.advanceTimersByTime(3000);
  toast?.dispatchEvent(new Event('pointerenter', { bubbles: true }));
  vi.advanceTimersByTime(5000);
  flushSync();
  expect(toasts.items).toHaveLength(1);

  toast?.dispatchEvent(new Event('pointerleave', { bubbles: true }));
  vi.advanceTimersByTime(2100);
  flushSync();
  expect(toasts.items).toHaveLength(0);
});

it('keeps a focused toast open after the pointer leaves it', () => {
  vi.useFakeTimers();
  const { target } = mountWithState(Toaster);

  notify('Key rotated');
  flushSync();
  const toast = target.querySelector<HTMLElement>('.toast');
  toast?.dispatchEvent(new Event('focusin', { bubbles: true }));
  toast?.dispatchEvent(new Event('pointerenter', { bubbles: true }));
  toast?.dispatchEvent(new Event('pointerleave', { bubbles: true }));
  vi.advanceTimersByTime(10_000);
  flushSync();
  expect(toasts.items).toHaveLength(1);

  toast?.dispatchEvent(new Event('focusout', { bubbles: true }));
  vi.advanceTimersByTime(5000);
  flushSync();
  expect(toasts.items).toHaveLength(0);
});

it('respects dismiss-only mode for success and info toasts and persists preference', () => {
  vi.useFakeTimers();
  const storage = memoryStorage({ [TOAST_DISMISS_ONLY_STORAGE_KEY]: 'true' });
  const queue = createToastQueue(() => storage);

  expect(queue.dismissOnly).toBe(true);
  queue.push('Saved', 'success');
  queue.push('Copied', 'info');
  vi.advanceTimersByTime(30_000);
  expect(queue.items).toHaveLength(2);

  queue.setDismissOnly(false);
  expect(storage.getItem(TOAST_DISMISS_ONLY_STORAGE_KEY)).toBeNull();
  vi.advanceTimersByTime(5000);
  expect(queue.items).toHaveLength(0);

  queue.push('Will persist after toggle', 'success');
  vi.advanceTimersByTime(2000);
  queue.setDismissOnly(true);
  expect(storage.getItem(TOAST_DISMISS_ONLY_STORAGE_KEY)).toBe('true');
  vi.advanceTimersByTime(30_000);
  expect(queue.items).toHaveLength(1);
});

it('dismisses a toast when its close button is clicked', () => {
  const { target } = mountWithState(Toaster);

  notify('Saved', 'info');
  flushSync();
  expect(toasts.items).toHaveLength(1);

  target.querySelector<HTMLButtonElement>('button[aria-label="Dismiss"]')?.click();
  flushSync();
  expect(toasts.items).toHaveLength(0);
});
