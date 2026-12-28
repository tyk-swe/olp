import { flushSync } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { mountWithState } from '#test/mount.js';
import StatusAnnouncer from './StatusAnnouncer.svelte';

afterEach(() => {
  vi.useRealTimers();
});

describe('StatusAnnouncer', () => {
  it('mounts a persistent empty sr-only polite live region and stays silent initially', () => {
    const props = $state({ message: '', revision: 0 });
    const { target } = mountWithState(StatusAnnouncer, props);

    const status = target.querySelector('p.sr-only[role="status"]');
    expect(status).not.toBeNull();
    expect(status?.getAttribute('aria-atomic')).toBe('true');
    expect(status?.textContent).toBe('');
  });

  it('announces message updates in the pre-mounted live region and clears when emptied', () => {
    const props = $state({ message: '', revision: 0 });
    const { target } = mountWithState(StatusAnnouncer, props);
    const status = target.querySelector('p.sr-only[role="status"]')!;

    props.message = 'Arguments valid for search_docs.';
    props.revision = 1;
    flushSync();
    expect(status.textContent).toBe('Arguments valid for search_docs.');

    props.message = 'Quote calculated: 0.025 USD.';
    props.revision = 2;
    flushSync();
    expect(status.textContent).toBe('Quote calculated: 0.025 USD.');

    props.message = '';
    flushSync();
    expect(status.textContent).toBe('');
  });

  it('clears and re-announces identical consecutive messages when revision changes', () => {
    vi.useFakeTimers();
    const props = $state({ message: '', revision: 0 });
    const { target } = mountWithState(StatusAnnouncer, props);
    const status = target.querySelector('p.sr-only[role="status"]')!;

    props.message = 'Arguments valid for search_docs.';
    props.revision = 1;
    flushSync();
    expect(status.textContent).toBe('Arguments valid for search_docs.');

    props.revision = 2;
    flushSync();
    expect(status.textContent).toBe('');

    vi.runAllTimers();
    flushSync();
    expect(status.textContent).toBe('Arguments valid for search_docs.');
  });

  it('defers an initial non-empty message by one tick so the live region mounts before text appears', () => {
    vi.useFakeTimers();
    const { target } = mountWithState(StatusAnnouncer, { message: 'Ready' });
    const status = target.querySelector('p.sr-only[role="status"]')!;

    expect(status.textContent).toBe('');

    vi.runAllTimers();
    flushSync();
    expect(status.textContent).toBe('Ready');
  });
});
