import type { CreateQueryResult } from '@tanstack/svelte-query';
import { flushSync } from 'svelte';
import { expect, it } from 'vitest';
import { emptyCursorHistory } from '#lib/listing/pagination.js';
import type { CursorPage } from '#lib/management/http.js';
import { mountWithState } from '#test/mount.js';
import type { BatchJob } from './api.js';
import BatchJobList from './BatchJobList.svelte';
import { batchJobFilters, type BatchJobForm, type BatchJobListState } from './batchJobListState.js';

function batchJob(id: string, route: string): BatchJob {
  return {
    id,
    resource_id: `batch_${id}`,
    kind: 'batch',
    adapter: 'openai',
    surface: 'openai',
    line_operation: 'generation',
    api_key_id: '22222222-2222-2222-2222-222222222222',
    api_key_name: 'prod-batch-key',
    route,
    provider_id: '33333333-3333-3333-3333-333333333333',
    provider_name: 'OpenAI Prod',
    upstream_id: `upstream_${id}`,
    upstream_model: 'gpt-4o-mini',
    state: 'completed',
    settlement_state: 'closed',
    counts: { expected: 10, settled: 10, uncertain: 0, succeeded: 10, errored: 0, cancelled: 0, expired: 0 },
    last_error_class: null,
    input_file_id: 'file-in-1',
    output_file_id: 'file-out-1',
    error_file_id: null,
    parent_job_id: null,
    retry_job_ids: [],
    guardrail_summary: null,
    cancellable: false,
    retryable: false,
    expires_at: null,
    close_after: '2026-12-26T00:00:00Z',
    closed_at: '2026-12-25T23:00:00Z',
    created_at: '2026-12-25T22:00:00Z',
    updated_at: '2026-12-25T23:00:00Z'
  };
}

function makeListState(overrides: Partial<BatchJobForm> = {}): BatchJobListState {
  const form: BatchJobForm = { route: '', jobState: '', apiKeyId: '', providerId: '', ...overrides };
  return { ...emptyCursorHistory(), ...form, applied: batchJobFilters(form) };
}

function queryResult(items: BatchJob[]): CreateQueryResult<CursorPage<BatchJob>> {
  return {
    data: { items, nextCursor: null },
    isPending: false,
    isError: false,
    isFetching: false,
    isPlaceholderData: false,
    error: null,
    refetch: () => Promise.resolve()
  } as unknown as CreateQueryResult<CursorPage<BatchJob>>;
}

it('exposes table semantics and unique row-identifying View link labels', () => {
  const listState = $state(makeListState());
  const { target } = mountWithState(BatchJobList, {
    listState,
    problem: null,
    blocked: false,
    query: queryResult([batchJob('job-1', 'gpt-4o-batch'), batchJob('job-2', 'gpt-4o-batch')]),
    onApply: () => {},
    onClear: () => {}
  });

  const table = target.querySelector('table');
  expect(table?.querySelector('caption.sr-only')?.textContent).toBe('Asynchronous batch jobs');
  expect([...(table?.querySelectorAll('thead th') ?? [])].every((th) => th.getAttribute('scope') === 'col')).toBe(true);

  const labels = [...target.querySelectorAll('tbody a')].map((link) => link.getAttribute('aria-label'));
  expect(labels).toEqual(['View batch job gpt-4o-batch (job-1)', 'View batch job gpt-4o-batch (job-2)']);
  expect(new Set(labels).size).toBe(2);
});

it('announces batch job filter results in role="status" when filters are applied and cleared', () => {
  const props = $state({
    listState: makeListState(),
    problem: null as string | null,
    blocked: false,
    query: queryResult([batchJob('job-1', 'gpt-4o-batch'), batchJob('job-2', 'gpt-4o-batch')]),
    onApply: () => {},
    onClear: () => {}
  });
  const { target } = mountWithState(BatchJobList, props);

  const status = () => target.querySelector('[role="status"]')?.textContent?.trim();
  expect(status()).toBe('');

  props.listState = makeListState({ route: 'gpt-4o-batch' });
  props.query = queryResult([batchJob('job-1', 'gpt-4o-batch')]);
  flushSync();
  expect(status()).toBe('1 matching batch job');

  props.query = queryResult([]);
  flushSync();
  expect(status()).toBe('No matching batch jobs');

  props.listState = makeListState();
  props.query = queryResult([batchJob('job-1', 'gpt-4o-batch'), batchJob('job-2', 'gpt-4o-batch')]);
  flushSync();
  expect(status()).toBe('2 batch jobs');
});

it('renders distinct empty-state copy when unfiltered versus filtered', () => {
  const props = $state({
    listState: makeListState(),
    problem: null as string | null,
    blocked: false,
    query: queryResult([]),
    onApply: () => {},
    onClear: () => {}
  });
  const { target } = mountWithState(BatchJobList, props);

  expect(target.textContent).toContain('No batch jobs yet');
  expect(target.textContent).toContain('Submit a batch request through the gateway to monitor jobs here.');
  expect(target.textContent).not.toContain('No matching batch jobs');
  expect(target.textContent).not.toContain('Adjust or clear your filters');

  props.listState = makeListState({ route: 'gpt-4o-batch' });
  flushSync();

  expect(target.textContent).toContain('No matching batch jobs');
  expect(target.textContent).toContain('Adjust or clear your filters to view other batch jobs.');
  expect(target.textContent).not.toContain('No batch jobs yet');
});
