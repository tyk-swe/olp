<script lang="ts">
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import LiveRefreshControl, { type LiveRefreshIntervalOption } from '#lib/components/LiveRefreshControl.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { formatDurationMs } from '#lib/components/waterfall/waterfallTree.js';
  import { resolve } from '$app/paths';
  import { errorMessage, type CursorPage } from '#lib/management/http.js';
  import { cursorPaginationProps } from '#lib/listing/pagination.js';
  import { formatCost, formatDate, formatInteger } from '#lib/format.js';
  import { sessionDrilldownSearch, type RequestListState } from '#lib/features/usage/history/requestListState.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { RequestPollInterval, SessionSummary } from '#lib/domain/requests/api.js';

  const POLL_OPTIONS: readonly LiveRefreshIntervalOption[] = [
    { value: false, label: 'Off' },
    { value: 10_000, label: '10s' },
    { value: 30_000, label: '30s' }
  ];

  let {
    sessions,
    listState,
    queryProblem,
    pollInterval,
    onPollChange
  }: {
    sessions: CreateQueryResult<CursorPage<SessionSummary>>;
    listState: RequestListState;
    queryProblem: string | null;
    pollInterval: RequestPollInterval;
    onPollChange: (interval: RequestPollInterval) => void;
  } = $props();

  const empty = $derived(sessions.data?.items.length === 0 && listState.history.length === 0);
  const resultsShown = $derived(!sessions.isPending && !sessions.isError && !empty);
  const pollPaused = $derived(pollInterval !== false && Boolean(listState.cursor));

  async function refresh() {
    await sessions.refetch();
  }

  function handlePollChange(interval: number | false) {
    if (interval === 10_000 || interval === 30_000) onPollChange(interval);
    else onPollChange(false);
  }

  function sessionHref(sessionId: string): string {
    const search = sessionDrilldownSearch(listState.applied, sessionId, { fromSessions: true });
    return resolve(`requests${search ? `?${search}` : ''}`);
  }

  function errorBadgeLabel(count: number): string {
    return count === 1 ? '1 error' : `${formatInteger(count)} errors`;
  }

  function formatLatencyPair(session: SessionSummary): string {
    const total = formatDurationMs(session.total_latency_ms);
    const avg = session.avg_latency_ms == null ? '—' : formatDurationMs(session.avg_latency_ms);
    return `${total} / ${avg}`;
  }

  function formatWindowNote(session: SessionSummary): string {
    if (session.wall_duration_ms != null) {
      return `Span ${formatDurationMs(session.wall_duration_ms)}`;
    }
    if (session.first_started_at) {
      return `Started ${formatDate(session.first_started_at)}`;
    }
    return '';
  }
</script>

{#snippet statusCell(session: SessionSummary)}
  {#if session.error_count > 0}
    <StatusBadge tone="danger" label={errorBadgeLabel(session.error_count)} />
  {:else}
    <StatusBadge tone="success" label="OK" />
  {/if}
{/snippet}

{#snippet costCell(session: SessionSummary)}
  <span class:unpriced={session.unpriced_count > 0}>
    {session.estimated_cost == null ? '—' : formatCost(session.estimated_cost, session.currency)}
  </span>
{/snippet}

{#if !queryProblem}
  <div class="toolbar">
    <p class="muted" aria-live="polite">
      {#if sessions.data}
        {sessions.data.items.length} {sessions.data.items.length === 1 ? 'session' : 'sessions'} on this page
      {/if}
    </p>
    <div class="page-actions">
      <LiveRefreshControl
        small
        intervalOptions={POLL_OPTIONS}
        selectedInterval={pollInterval}
        onIntervalChange={handlePollChange}
        pauseReason={pollPaused ? 'Live paused on older page' : undefined}
        refreshing={sessions.isFetching}
        lastUpdatedAt={sessions.dataUpdatedAt}
        onRefresh={refresh}
      />
    </div>
  </div>

  <div class="desktop-results">
    <QueryTable
      query={sessions}
      rows={sessions.data?.items}
      key={(session) => session.session_id}
      label="Session results"
      loading="Loading sessions…"
      columns={[
        'Session ID',
        'Active window',
        { label: 'Turns', num: true },
        'Status',
        { label: 'Total / avg latency', num: true },
        { label: 'Tokens', num: true },
        { label: 'Cost', num: true },
        { label: 'Timeline', hidden: true }
      ]}
      caption="Grouped sessions, most recent activity first"
      emptyTitle="No matching sessions"
      emptyText="Adjust the filters above or attach session attribution to gateway requests to browse multi-turn sessions."
      emptyWhen={empty}
      failure={errorMessage(sessions.error, 'Session summaries are unavailable.')}
      retryLabel="Try again"
      busy={sessions.isPlaceholderData}
    >
      {#snippet row(session)}
        <td>
          <a
            class="session-id-link mono"
            href={sessionHref(session.session_id)}
            aria-label={`Inspect session ${session.session_id}`}
          >
            {session.session_id}
          </a>
        </td>
        <td>
          {session.last_completed_at ? formatDate(session.last_completed_at) : '—'}
          {#if formatWindowNote(session)}
            <small>{formatWindowNote(session)}</small>
          {/if}
        </td>
        <td class="num mono">{formatInteger(session.request_count)}</td>
        <td>
          {@render statusCell(session)}
        </td>
        <td class="num mono">{formatLatencyPair(session)}</td>
        <td class="num mono">
          {formatInteger(session.input_tokens)} in / {formatInteger(session.output_tokens)} out
          {#if session.cached_input_tokens > 0}
            <small>{formatInteger(session.cached_input_tokens)} cached</small>
          {/if}
        </td>
        <td class="num mono">
          {@render costCell(session)}
        </td>
        <td>
          <a
            class="table-link"
            href={sessionHref(session.session_id)}
            aria-label={`Open timeline for session ${session.session_id}`}
          >
            Timeline
          </a>
        </td>
      {/snippet}
    </QueryTable>
  </div>

  {#if resultsShown}
    <ul class="mobile-results" aria-label="Session results">
      {#each sessions.data?.items ?? [] as session (session.session_id)}
        <li class="card">
          <div class="mobile-result-heading">
            <div>
              <strong class="mono">{session.session_id}</strong>
              <small>
                {formatInteger(session.request_count)}
                {session.request_count === 1 ? 'turn' : 'turns'}
                {#if session.wall_duration_ms != null}
                  · {formatDurationMs(session.wall_duration_ms)}
                {/if}
              </small>
            </div>
            {@render statusCell(session)}
          </div>
          <dl class="fact-grid fact-grid-2">
            <div>
              <dt>Last activity</dt>
              <dd>{session.last_completed_at ? formatDate(session.last_completed_at) : '—'}</dd>
            </div>
            <div>
              <dt>Total / avg latency</dt>
              <dd class="mono">{formatLatencyPair(session)}</dd>
            </div>
            <div>
              <dt>Tokens</dt>
              <dd class="mono">
                {formatInteger(session.input_tokens)} in / {formatInteger(session.output_tokens)} out
              </dd>
            </div>
            <div>
              <dt>Cost</dt>
              <dd class="mono">
                {@render costCell(session)}
              </dd>
            </div>
          </dl>
          <div class="mobile-card-actions">
            <a
              class="button button-secondary"
              href={sessionHref(session.session_id)}
              aria-label={`Open timeline for session ${session.session_id}`}
            >
              Open timeline
            </a>
          </div>
        </li>
      {/each}
    </ul>
    <CursorPagination
      {...cursorPaginationProps(listState, sessions.isPlaceholderData ? null : sessions.data?.nextCursor)}
      label="Session pages"
    />
  {/if}
{/if}

<style>
  .session-id-link {
    color: var(--foreground);
    text-decoration: none;
    overflow-wrap: anywhere;
  }
  .session-id-link:hover {
    text-decoration: underline;
    text-underline-offset: 0.15em;
  }
  .table-link {
    white-space: nowrap;
  }
  td small {
    display: block;
    margin-top: 0.15rem;
    color: var(--foreground-muted);
  }
  .mobile-results {
    display: none;
  }
  .mobile-results li {
    padding: var(--pad-card);
  }
  .mobile-result-heading {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 0.75rem;
  }
  .mobile-result-heading strong,
  .mobile-result-heading small {
    display: block;
  }
  .mobile-result-heading strong {
    overflow-wrap: anywhere;
  }
  .mobile-result-heading small {
    margin-top: 0.15rem;
    color: var(--foreground-muted);
  }
  .mobile-card-actions {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
    margin-top: var(--space);
  }
  .mobile-card-actions .button {
    flex: 1 1 8rem;
  }
  .mobile-results dl {
    --fact-dd-gap: 0.15rem;
  }
  @media (max-width: 40rem) {
    .desktop-results :global(.scroll-table) {
      display: none;
    }
    .mobile-results {
      display: grid;
      gap: 0.75rem;
      margin-top: var(--space);
    }
  }
</style>
