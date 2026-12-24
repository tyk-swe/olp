import { afterEach, expect, it, vi } from 'vitest';
import { createRawSnippet, flushSync } from 'svelte';
import { mountWithState } from '#test/mount.js';
import Dialog from './Dialog.svelte';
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

const emptyBody = createRawSnippet<[() => void]>(() => ({ render: () => '<p>Body</p>' }));

afterEach(() => {
  toasts.clear();
  toasts.setDismissOnly(false);
  localStorage.removeItem(TOAST_DISMISS_ONLY_STORAGE_KEY);
  vi.useRealTimers();
});

it('mounts persistent sr-only polite and assertive live regions outside the popover host', () => {
  const { target } = mountWithState(Toaster);

  const toaster = target.querySelector<HTMLElement>('.toaster');
  expect(toaster?.getAttribute('role')).toBeNull();
  expect(toaster?.getAttribute('aria-live')).toBeNull();

  for (const region of target.querySelectorAll<HTMLElement>('.toast-region')) {
    expect(region.getAttribute('role')).toBeNull();
    expect(region.getAttribute('aria-live')).toBeNull();
    expect(region.getAttribute('aria-atomic')).toBeNull();
  }

  const assertiveRegion = target.querySelector<HTMLElement>('.sr-only[role="alert"]');
  const politeRegion = target.querySelector<HTMLElement>('.sr-only[role="status"][aria-live="polite"]');
  expect(assertiveRegion).not.toBeNull();
  expect(toaster?.contains(assertiveRegion)).toBe(false);
  expect(assertiveRegion?.getAttribute('aria-atomic')).toBe('false');
  expect(politeRegion).not.toBeNull();
  expect(toaster?.contains(politeRegion)).toBe(false);
  expect(politeRegion?.getAttribute('aria-atomic')).toBe('false');

  notify('Saved settings', 'success', { label: 'Review', href: '/settings' });
  notify('Copied key', 'info');
  notify('Rate limit near', 'warning');
  notify('Request failed', 'danger');
  flushSync();

  expect(politeRegion?.textContent).toContain('Saved settings');
  expect(politeRegion?.textContent).toContain('Copied key');
  expect(politeRegion?.textContent).not.toContain('Rate limit near');
  expect(politeRegion?.textContent).not.toContain('Request failed');
  expect(politeRegion?.querySelector('a, button')).toBeNull();

  expect(assertiveRegion?.textContent).toContain('Rate limit near');
  expect(assertiveRegion?.textContent).toContain('Request failed');
  expect(assertiveRegion?.textContent).not.toContain('Saved settings');
  expect(assertiveRegion?.textContent).not.toContain('Copied key');
  expect(assertiveRegion?.querySelector('a, button')).toBeNull();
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

it('promotes the toaster into the top layer, re-promotes above newly opened dialogs, and hides when cleared', () => {
  const { target } = mountWithState(Toaster, undefined, { attach: true });
  const toaster = target.querySelector<HTMLDivElement>('.toaster')!;
  expect(toaster.getAttribute('popover')).toBe('manual');

  const events: string[] = [];
  const originalShow = toaster.showPopover.bind(toaster);
  const originalHide = toaster.hidePopover.bind(toaster);
  vi.spyOn(toaster, 'showPopover').mockImplementation(() => {
    events.push('show');
    originalShow();
  });
  vi.spyOn(toaster, 'hidePopover').mockImplementation(() => {
    events.push('hide');
    originalHide();
  });

  notify('Policy draft saved');
  flushSync();
  expect(events).toEqual(['show']);
  expect(toaster.dataset.popoverOpen).toBe('');

  events.length = 0;
  mountWithState(Dialog, { title: 'Policy', placement: 'side', children: emptyBody }, { attach: true });
  flushSync();
  expect(events).toEqual(['hide', 'show']);
  expect(toaster.dataset.popoverOpen).toBe('');

  events.length = 0;
  toasts.clear();
  flushSync();
  expect(events).toEqual(['hide']);
  expect(toaster.dataset.popoverOpen).toBeUndefined();
});

it('keeps the popover open without toggling when additional toasts arrive', () => {
  const { target } = mountWithState(Toaster, undefined, { attach: true });
  const toaster = target.querySelector<HTMLDivElement>('.toaster')!;

  const events: string[] = [];
  const originalShow = toaster.showPopover.bind(toaster);
  const originalHide = toaster.hidePopover.bind(toaster);
  vi.spyOn(toaster, 'showPopover').mockImplementation(() => {
    events.push('show');
    originalShow();
  });
  vi.spyOn(toaster, 'hidePopover').mockImplementation(() => {
    events.push('hide');
    originalHide();
  });

  notify('First notice', 'success', { label: 'Inspect', href: '/inspect' });
  flushSync();
  expect(events).toEqual(['show']);

  const actionLink = target.querySelector<HTMLAnchorElement>('a.toast-action')!;
  actionLink.focus();
  expect(document.activeElement).toBe(actionLink);

  events.length = 0;
  notify('Second notice', 'info');
  flushSync();
  expect(events).toEqual([]);
  expect(document.activeElement).toBe(actionLink);
  expect(toaster.dataset.popoverOpen).toBe('');
});

it('defers layer promotion while focus is inside the toaster and promotes once focus leaves', () => {
  const { target } = mountWithState(Toaster, undefined, { attach: true });
  const toaster = target.querySelector<HTMLDivElement>('.toaster')!;
  const outside = document.createElement('button');
  outside.type = 'button';
  outside.textContent = 'Outside';
  target.append(outside);

  const events: string[] = [];
  const originalShow = toaster.showPopover.bind(toaster);
  const originalHide = toaster.hidePopover.bind(toaster);
  vi.spyOn(toaster, 'showPopover').mockImplementation(() => {
    events.push('show');
    originalShow();
  });
  vi.spyOn(toaster, 'hidePopover').mockImplementation(() => {
    events.push('hide');
    originalHide();
  });

  notify('Route published', 'success', { label: 'Open route', href: '/routes/1' });
  flushSync();
  expect(events).toEqual(['show']);

  const actionLink = target.querySelector<HTMLAnchorElement>('a.toast-action')!;
  const dismissButton = target.querySelector<HTMLButtonElement>('button[aria-label="Dismiss"]')!;
  actionLink.focus();
  expect(document.activeElement).toBe(actionLink);

  events.length = 0;
  toasts.promote();
  flushSync();
  expect(events).toEqual([]);
  expect(document.activeElement).toBe(actionLink);

  dismissButton.focus();
  flushSync();
  expect(events).toEqual([]);
  expect(document.activeElement).toBe(dismissButton);

  outside.focus();
  flushSync();
  expect(events).toEqual(['hide', 'show']);
  expect(document.activeElement).toBe(outside);
  expect(toaster.dataset.popoverOpen).toBe('');
});

it('falls back without throwing when the Popover API is unavailable', () => {
  const originalShow = HTMLElement.prototype.showPopover;
  const originalHide = HTMLElement.prototype.hidePopover;
  Object.defineProperty(HTMLElement.prototype, 'showPopover', { value: undefined, configurable: true, writable: true });
  Object.defineProperty(HTMLElement.prototype, 'hidePopover', { value: undefined, configurable: true, writable: true });

  try {
    const { target } = mountWithState(Toaster);
    expect(() => {
      notify('Saved without popover');
      flushSync();
      toasts.promote();
      flushSync();
      toasts.clear();
      flushSync();
    }).not.toThrow();
    expect(target.querySelector('.toaster')).not.toBeNull();
  } finally {
    Object.defineProperty(HTMLElement.prototype, 'showPopover', {
      value: originalShow,
      configurable: true,
      writable: true
    });
    Object.defineProperty(HTMLElement.prototype, 'hidePopover', {
      value: originalHide,
      configurable: true,
      writable: true
    });
  }
});

it('renders an optional action link and dismisses the toast when clicked', () => {
  const { target } = mountWithState(Toaster);

  notify('Route published as revision 4.', 'success', {
    label: 'Test in Playground',
    href: '/playground?route=gpt-4o-prod'
  });
  flushSync();

  const link = target.querySelector<HTMLAnchorElement>('a.toast-action');
  expect(link?.textContent?.trim()).toBe('Test in Playground');
  expect(link?.getAttribute('href')).toBe('/playground?route=gpt-4o-prod');

  link?.addEventListener('click', (event) => event.preventDefault());
  link?.click();
  flushSync();
  expect(toasts.items).toHaveLength(0);
});
