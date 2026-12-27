import { flushSync } from 'svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import { auditList, auditUrl } from '#lib/features/access/audit/auditListState.js';
import { requestList, requestUrl } from '#lib/features/usage/history/requestListState.js';
import { mountState } from '#test/mount.js';

const mockPage = vi.hoisted(() => ({ url: new URL('http://console.test/audit') }));

vi.mock('$app/navigation', () => ({ goto: vi.fn() }));
vi.mock('$app/paths', () => ({ resolve: (path: string) => (path.startsWith('/') ? path : `/${path}`) }));
vi.mock('$app/state', () => ({ page: mockPage }));

describe('filteredUrlList hasUnappliedChanges', () => {
  it('tracks normalized draft edits and invalid draft inputs for auditList', () => {
    mockPage.url = new URL('http://console.test/audit?outcome=success&occurred_after=2026-12-27T10:00:00Z');
    onTestFinished(() => {
      mockPage.url = new URL('http://console.test/audit');
    });

    const { value } = mountState(() => {
      const state = $state(auditUrl.state(mockPage.url.searchParams));
      const filters = auditList.useFilters(() => state);
      return { state, filters };
    });

    // Clean initial state with preserved time field
    expect(value.filters.hasUnappliedChanges).toBe(false);

    // Whitespace-only edit on an empty text field stays clean
    value.state.resourceId = '   ';
    flushSync();
    expect(value.filters.hasUnappliedChanges).toBe(false);

    // Meaningful edit marks filters dirty
    value.state.outcome = 'failure';
    flushSync();
    expect(value.filters.hasUnappliedChanges).toBe(true);

    // Reverting to applied value clears dirty state
    value.state.outcome = 'success';
    flushSync();
    expect(value.filters.hasUnappliedChanges).toBe(false);

    // Invalid draft time marks filters dirty even when normalized query omits it
    value.state.occurredBefore = 'not-a-timestamp';
    flushSync();
    expect(value.filters.hasUnappliedChanges).toBe(true);
  });

  it('tracks normalized draft edits and invalid draft inputs for requestList', () => {
    mockPage.url = new URL('http://console.test/requests?model=gpt-4o');
    onTestFinished(() => {
      mockPage.url = new URL('http://console.test/audit');
    });

    const { value } = mountState(() => {
      const state = $state(requestUrl.state(mockPage.url.searchParams));
      const filters = requestList.useFilters(() => state);
      return { state, filters };
    });

    expect(value.filters.hasUnappliedChanges).toBe(false);

    // Trimmed equivalent value stays clean
    value.state.model = ' gpt-4o ';
    flushSync();
    expect(value.filters.hasUnappliedChanges).toBe(false);

    // Changing model marks dirty
    value.state.model = 'claude-sonnet-4-6';
    flushSync();
    expect(value.filters.hasUnappliedChanges).toBe(true);

    // Reverting model clears dirty
    value.state.model = 'gpt-4o';
    flushSync();
    expect(value.filters.hasUnappliedChanges).toBe(false);

    // Invalid status code marks dirty
    value.state.statusCode = 'abc';
    flushSync();
    expect(value.filters.hasUnappliedChanges).toBe(true);
  });
});
