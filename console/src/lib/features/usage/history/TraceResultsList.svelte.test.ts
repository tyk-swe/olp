import { expect, it } from 'vitest';
import { mountWithState } from '#test/mount.js';
import type { CursorPage } from '#lib/management/http.js';
import type { TraceListItem } from '#lib/domain/requests/api.js';
import type { CreateQueryResult } from '@tanstack/svelte-query';
import TraceResultsList from './TraceResultsList.svelte';
import { requestUrl } from './requestListState.js';

function fakeQuery(
  overrides: Partial<CreateQueryResult<CursorPage<TraceListItem>>> = {}
): CreateQueryResult<CursorPage<TraceListItem>> {
  return {
    data: { items: [], nextCursor: null },
    error: null,
    isPending: false,
    isError: false,
    isFetching: false,
    isPlaceholderData: false,
    dataUpdatedAt: Date.now(),
    refetch: async () => ({}) as never,
    ...overrides
  } as CreateQueryResult<CursorPage<TraceListItem>>;
}

it('renders grouped traces with spans, requests, error badge, duration, tokens, cost, and waterfall links', () => {
  const traceId = '8e104c9a001122334455667788993f04';
  const listState = $state(requestUrl.state(new URLSearchParams('view=traces')));
  const traces = fakeQuery({
    data: {
      items: [
        {
          trace_id: traceId,
          latest_activity_at: '2026-05-01T12:00:00Z',
          first_started_at: '2026-05-01T11:59:58Z',
          primary_route: 'rag-pipeline',
          primary_operation: 'embeddings',
          request_count: 2,
          span_count: 4,
          error_count: 1,
          total_duration_ms: 1840,
          input_tokens: 2140,
          output_tokens: 0,
          cached_input_tokens: 120,
          estimated_cost: '0.0004',
          charge: '0.0004',
          currency: 'USD',
          unpriced: false
        }
      ],
      nextCursor: 'next-tok'
    }
  });

  const { target } = mountWithState(TraceResultsList, {
    traces,
    listState,
    queryProblem: null,
    pollInterval: false,
    onPollChange: () => {}
  });

  expect(target.textContent).toContain('1 trace on this page');
  expect(target.textContent).toContain('8e104c9a…3f04');
  expect(target.textContent).toContain('rag-pipeline');
  expect(target.textContent).toContain('4 spans · 2 reqs');
  expect(target.textContent).toContain('1 error');
  expect(target.textContent).toContain('2,140 in / 0 out');
  expect(target.textContent).toContain('120 cached');

  const waterfallLink = target.querySelector<HTMLAnchorElement>(
    `a.table-link[href="/traces/${traceId}?return=view%3Dtraces"]`
  );
  expect(waterfallLink?.textContent?.trim()).toBe('Waterfall');
  expect(target.textContent).toContain('Next');
});

it('forwards project_id and active Traces tab filters in return query on waterfall links', () => {
  const traceId = '8e104c9a001122334455667788993f04';
  const listState = $state(
    requestUrl.state(new URLSearchParams('view=traces&project_id=proj-gateway&status_class=errors'))
  );
  const traces = fakeQuery({
    data: {
      items: [
        {
          trace_id: traceId,
          latest_activity_at: '2026-05-01T12:00:00Z',
          first_started_at: '2026-05-01T11:59:58Z',
          primary_route: 'rag-pipeline',
          primary_operation: 'generation',
          request_count: 1,
          span_count: 2,
          error_count: 1,
          total_duration_ms: 900,
          input_tokens: 100,
          output_tokens: 40,
          cached_input_tokens: 0,
          estimated_cost: '0.0010',
          charge: '0.0010',
          currency: 'USD',
          unpriced: false
        }
      ],
      nextCursor: null
    }
  });

  const { target } = mountWithState(TraceResultsList, {
    traces,
    listState,
    queryProblem: null,
    pollInterval: false,
    onPollChange: () => {}
  });

  const link = target.querySelector<HTMLAnchorElement>('a.trace-id-link');
  expect(link).not.toBeNull();
  const parsed = new URL(link!.getAttribute('href')!, 'http://console.test');
  expect(parsed.pathname).toBe(`/traces/${traceId}`);
  expect(parsed.searchParams.get('project_id')).toBe('proj-gateway');
  expect(parsed.searchParams.get('return')).toBe('view=traces&project_id=proj-gateway&status_class=errors');
});

it('renders empty state when no traces match', () => {
  const listState = $state(requestUrl.state(new URLSearchParams('view=traces')));
  const { target } = mountWithState(TraceResultsList, {
    traces: fakeQuery(),
    listState,
    queryProblem: null,
    pollInterval: false,
    onPollChange: () => {}
  });

  expect(target.textContent).toContain('No matching traces');
});
