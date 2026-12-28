import { afterEach, beforeEach, expect, vi } from 'vitest';
import { toasts } from '#lib/components/toasts.svelte.js';
import { authLifecycle } from '#lib/session/lifecycle.js';

beforeEach(() => {
  vi.spyOn(console, 'warn');
});

afterEach(() => {
  toasts.clear();
  authLifecycle.reset();
  globalThis.localStorage?.clear();
  expect(vi.mocked(console.warn).mock.calls.filter(([message]) => String(message).includes('[svelte]'))).toEqual([]);
});
