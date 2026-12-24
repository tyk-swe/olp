import { flushSync, mount, unmount } from 'svelte';
import { expect, it, vi } from 'vitest';
import { findButton } from '#test/mount.js';
import InlineQueryError from './InlineQueryError.svelte';

it('renders an alert with the formatted error message and calls refetch on Retry', () => {
  const target = document.createElement('div');
  const refetch = vi.fn(async () => ({}));
  const component = mount(InlineQueryError, {
    target,
    props: { query: { isError: true, error: new Error('Catalog service unavailable'), isFetching: false, refetch } }
  });
  flushSync();

  const alert = target.querySelector('[role="alert"]');
  expect(alert?.textContent).toContain('Catalog service unavailable');
  const retry = findButton(target, 'Retry');
  expect(retry).not.toBeNull();
  expect(retry?.disabled).toBe(false);
  retry?.click();
  expect(refetch).toHaveBeenCalledOnce();

  void unmount(component);
});

it('disables Retry while the query is fetching', () => {
  const target = document.createElement('div');
  const refetch = vi.fn(async () => ({}));
  const component = mount(InlineQueryError, {
    target,
    props: { query: { isError: true, error: new Error('Temporary failure'), isFetching: true, refetch } }
  });
  flushSync();

  const retry = findButton(target, 'Retry');
  expect(retry?.disabled).toBe(true);

  void unmount(component);
});

it('renders nothing when the query is not in an error state', () => {
  const target = document.createElement('div');
  const component = mount(InlineQueryError, {
    target,
    props: { query: { isError: false, error: null, isFetching: false, refetch: vi.fn(async () => ({})) } }
  });
  flushSync();

  expect(target.querySelector('[role="alert"]')).toBeNull();

  void unmount(component);
});
