import type { CreateQueryResult } from '@tanstack/svelte-query';
import { expect, it } from 'vitest';
import { emptyCursorHistory } from '#lib/listing/pagination.js';
import type { CursorPage } from '#lib/management/http.js';
import { json, serve } from '#lib/session/test/transport.js';
import { mountWithState } from '#test/mount.js';
import type { MediaJob } from './api.js';
import MediaJobList from './MediaJobList.svelte';
import { mediaJobFilters, type MediaJobListState } from './mediaJobListState.js';

function mediaJob(id: string, route: string, overrides: Partial<MediaJob> = {}): MediaJob {
  return {
    id,
    api_key_id: 'key_1',
    content_available: false,
    etag: 'etag-1',
    surface: 'openai',
    route,
    operation: 'image_generation',
    provider_id: 'prov_1',
    provider_name: 'OpenAI',
    provider_model: 'gpt-image-1',
    state: 'running',
    lifecycle: 'active',
    progress_percent: 40,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:01:00Z',
    ...overrides
  };
}

function emptyListState(): MediaJobListState {
  const form = {
    route: '',
    jobState: '',
    lifecycle: '',
    apiKeyId: '',
    providerId: '',
    createdAfter: '',
    createdBefore: ''
  };
  return { ...emptyCursorHistory(), ...form, applied: mediaJobFilters(form) };
}

function queryResult(items: MediaJob[]): CreateQueryResult<CursorPage<MediaJob>> {
  return {
    data: { items, nextCursor: null },
    isPending: false,
    isError: false,
    isFetching: false,
    isPlaceholderData: false,
    error: null,
    refetch: () => Promise.resolve()
  } as unknown as CreateQueryResult<CursorPage<MediaJob>>;
}

it('exposes table semantics and unique row-identifying View link labels', () => {
  const listState = $state(emptyListState());
  const { target } = mountWithState(MediaJobList, {
    listState,
    problem: null,
    blocked: false,
    query: queryResult([mediaJob('job-1', 'images/prod'), mediaJob('job-2', 'images/prod')]),
    onApply: () => {},
    onClear: () => {}
  });

  const table = target.querySelector('table');
  expect(table?.querySelector('caption.sr-only')?.textContent).toBe('Asynchronous media jobs');
  expect([...(table?.querySelectorAll('thead th') ?? [])].every((th) => th.getAttribute('scope') === 'col')).toBe(true);

  const labels = [...target.querySelectorAll('tbody a')].map((link) => link.getAttribute('aria-label'));
  expect(labels).toEqual(['View media job images/prod (job-1)', 'View media job images/prod (job-2)']);
  expect(new Set(labels).size).toBe(2);
});

it('renders provider as a role-gated link without raw provider_id subline and falls back cleanly', () => {
  serve(() => json({ items: [] }), ['read']);
  const listState = $state(emptyListState());
  const { target: allowed } = mountWithState(MediaJobList, {
    listState,
    problem: null,
    blocked: false,
    query: queryResult([
      mediaJob('job-1', 'images/prod', { provider_id: 'prov_1', provider_name: 'OpenAI' }),
      mediaJob('job-2', 'images/prod', { provider_id: 'prov_deleted', provider_name: '' })
    ]),
    onApply: () => {},
    onClear: () => {}
  });

  const providerLink = allowed.querySelector<HTMLAnchorElement>('a[href="/providers/prov_1"]');
  expect(providerLink?.textContent?.trim()).toBe('OpenAI');
  expect(allowed.textContent).not.toContain('prov_1');

  const deletedLink = allowed.querySelector<HTMLAnchorElement>('a[href="/providers/prov_deleted"]');
  expect(deletedLink?.textContent?.trim()).toBe('prov_deleted');
  expect(deletedLink?.classList.contains('mono')).toBe(true);

  serve(() => json({ items: [] }), []);
  const restrictedListState = $state(emptyListState());
  const { target: restricted } = mountWithState(MediaJobList, {
    listState: restrictedListState,
    problem: null,
    blocked: false,
    query: queryResult([mediaJob('job-1', 'images/prod', { provider_id: 'prov_1', provider_name: 'OpenAI' })]),
    onApply: () => {},
    onClear: () => {}
  });

  expect(restricted.querySelector('a[href="/providers/prov_1"]')).toBeNull();
  expect(restricted.textContent).toContain('OpenAI');
  expect(restricted.textContent).not.toContain('prov_1');
});
