import { createRawSnippet, flushSync, mount, unmount } from 'svelte';
import { expect, it, vi } from 'vitest';
import { findButton } from '#test/mount.js';
import QueryError from './QueryError.svelte';

it('calls custom onRetry when provided and renders secondaryActions alongside Retry', () => {
  const target = document.createElement('div');
  const refetch = vi.fn(async () => ({}));
  const onRetry = vi.fn();
  const secondaryActions = createRawSnippet(() => ({
    render: () => '<a class="button button-secondary button-sm" href="/keys">All API keys</a>'
  }));
  const component = mount(QueryError, {
    target,
    props: {
      query: { isError: true, error: new Error('API key load failed'), isFetching: false, refetch },
      title: 'API key didn’t load',
      onRetry,
      secondaryActions
    }
  });
  flushSync();

  const alert = target.querySelector('[role="alert"]');
  expect(alert?.textContent).toContain('API key didn’t load');
  expect(alert?.textContent).toContain('API key load failed');
  expect(target.querySelector('a[href="/keys"]')?.textContent?.trim()).toBe('All API keys');

  findButton(target, 'Retry')!.click();
  expect(onRetry).toHaveBeenCalledOnce();
  expect(refetch).not.toHaveBeenCalled();

  void unmount(component);
});
