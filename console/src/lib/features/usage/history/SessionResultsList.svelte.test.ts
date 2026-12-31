import { expect, it } from 'vitest';
import { mountWithState } from '#test/mount.js';
import type { CursorPage } from '#lib/management/http.js';
import type { SessionSummary } from '#lib/domain/requests/api.js';
import type { CreateQueryResult } from '@tanstack/svelte-query';
import SessionResultsList from './SessionResultsList.svelte';
import { requestUrl } from './requestListState.js';

function fakeQuery(
  overrides: Partial<CreateQueryResult<CursorPage<SessionSummary>>> = {}
): CreateQueryResult<CursorPage<SessionSummary>> {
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
  } as CreateQueryResult<CursorPage<SessionSummary>>;
}

it('renders grouped sessions with turn count, error badge, latencies, tokens, cost, and session timeline links', () => {
  const listState = $state(requestUrl.state(new URLSearchParams('view=sessions')));
  const sessions = fakeQuery({
    data: {
      items: [
        {
          session_id: 'conv-abc-123',
          request_count: 5,
          error_count: 2,
          total_latency_ms: 4250,
          avg_latency_ms: 850,
          max_latency_ms: 1400,
          wall_duration_ms: 35000,
          first_started_at: '2026-05-01T12:00:00Z',
          last_completed_at: '2026-05-01T12:00:35Z',
          input_tokens: 6200,
          output_tokens: 1850,
          cached_input_tokens: 500,
          cache_write_input_tokens: 0,
          estimated_cost: '0.0241',
          charge: '0.0241',
          currency: 'USD',
          unpriced_count: 0
        }
      ],
      nextCursor: 'sess-next'
    }
  });

  const { target } = mountWithState(SessionResultsList, {
    sessions,
    listState,
    queryProblem: null,
    pollInterval: false,
    onPollChange: () => {}
  });

  expect(target.textContent).toContain('1 session on this page');
  expect(target.textContent).toContain('conv-abc-123');
  expect(target.textContent).toContain('2 errors');
  expect(target.textContent).toContain('6,200 in / 1,850 out');
  expect(target.textContent).toContain('500 cached');

  const timelineLink = target.querySelector<HTMLAnchorElement>(
    'a.table-link[href="/requests?session_id=conv-abc-123"]'
  );
  expect(timelineLink?.textContent?.trim()).toBe('Timeline');
  expect(target.textContent).toContain('Next');
});

it('renders empty state when no sessions match', () => {
  const listState = $state(requestUrl.state(new URLSearchParams('view=sessions')));
  const { target } = mountWithState(SessionResultsList, {
    sessions: fakeQuery(),
    listState,
    queryProblem: null,
    pollInterval: false,
    onPollChange: () => {}
  });

  expect(target.textContent).toContain('No matching sessions');
});
