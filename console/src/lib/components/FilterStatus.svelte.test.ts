import { flushSync } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { SEARCH_DEBOUNCE_MS } from '#lib/listing/search.svelte.js';
import { mountWithState } from '#test/mount.js';
import FilterStatus from './FilterStatus.svelte';

afterEach(() => {
  vi.useRealTimers();
});

describe('FilterStatus', () => {
  it('mounts an empty persistent live region and stays quiet during initial unfiltered loads', () => {
    vi.useFakeTimers();
    const props = $state({ count: 0, filtering: false, itemLabel: ['plugin', 'plugins'] as const, filterKey: '' });
    const { target } = mountWithState(FilterStatus, props);

    const status = target.querySelector('p.sr-only[role="status"]');
    expect(status).not.toBeNull();
    expect(status?.getAttribute('aria-atomic')).toBe('true');
    expect(status?.textContent).toBe('');

    props.count = 8;
    flushSync();
    vi.advanceTimersByTime(SEARCH_DEBOUNCE_MS);
    expect(status?.textContent).toBe('');
  });

  it('debounces client-side typing and announces settled counts and restored counts on clear', () => {
    vi.useFakeTimers();
    const props = $state({ count: 5, filtering: false, itemLabel: ['plugin', 'plugins'] as const, filterKey: '' });
    const { target } = mountWithState(FilterStatus, props);
    const status = target.querySelector('p.sr-only[role="status"]')!;

    props.filtering = true;
    props.count = 2;
    props.filterKey = 'o';
    flushSync();
    expect(status.textContent).toBe('');

    vi.advanceTimersByTime(SEARCH_DEBOUNCE_MS - 50);
    props.count = 1;
    props.filterKey = 'op';
    flushSync();
    expect(status.textContent).toBe('');

    vi.advanceTimersByTime(SEARCH_DEBOUNCE_MS - 50);
    expect(status.textContent).toBe('');

    vi.advanceTimersByTime(50);
    flushSync();
    expect(status.textContent).toBe('1 matching plugin');

    // Clearing filters announces the restored count after debounce.
    props.filtering = false;
    props.count = 5;
    props.filterKey = '';
    flushSync();
    expect(status.textContent).toBe('');

    vi.advanceTimersByTime(SEARCH_DEBOUNCE_MS);
    flushSync();
    expect(status.textContent).toBe('5 plugins');
  });

  it('resets and re-announces repeated zero-match searches when filterKey changes', () => {
    vi.useFakeTimers();
    const props = $state({ count: 0, filtering: true, itemLabel: ['route', 'routes'] as const, filterKey: 'zzz' });
    const { target } = mountWithState(FilterStatus, props);
    const status = target.querySelector('p.sr-only[role="status"]')!;

    vi.advanceTimersByTime(SEARCH_DEBOUNCE_MS);
    flushSync();
    expect(status.textContent).toBe('No matching routes');

    props.filterKey = 'zzzz';
    flushSync();
    expect(status.textContent).toBe('');

    vi.advanceTimersByTime(SEARCH_DEBOUNCE_MS);
    flushSync();
    expect(status.textContent).toBe('No matching routes');
  });

  it('suppresses while pending and announces immediately when debounceMs is 0', () => {
    const props = $state({
      count: 3,
      filtering: true,
      paginated: true,
      pending: true,
      debounceMs: 0,
      itemLabel: ['model', 'models'] as const
    });
    const { target } = mountWithState(FilterStatus, props);
    const status = target.querySelector('p.sr-only[role="status"]')!;

    expect(status.textContent).toBe('');

    props.pending = false;
    flushSync();
    expect(status.textContent).toBe('3 matching models on this page');
  });
});
