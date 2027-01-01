<script lang="ts">
  import ErrorCountBadge from './ErrorCountBadge.svelte';
  import HistoryResultsShell from './HistoryResultsShell.svelte';
  import { formatDurationMs } from '#lib/components/waterfall/waterfallTree.js';
  import { resolve } from '$app/paths';
  import type { CursorPage } from '#lib/management/http.js';
  import { formatCost, formatDate, formatInteger } from '#lib/format.js';
  import { sessionDrilldownSearch, type RequestListState } from '#lib/features/usage/history/requestListState.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { RequestPollInterval, SessionSummary } from '#lib/domain/requests/api.js';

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

  function sessionHref(sessionId: string): string {
    const search = sessionDrilldownSearch(listState.applied, sessionId, { fromSessions: true });
    return resolve(`requests${search ? `?${search}` : ''}`);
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

{#snippet costCell(session: SessionSummary)}
  <span class:unpriced={session.unpriced_count > 0}>
    {session.estimated_cost == null ? '—' : formatCost(session.estimated_cost, session.currency)}
  </span>
{/snippet}

<HistoryResultsShell
  query={sessions}
  {listState}
  {queryProblem}
  {pollInterval}
  {onPollChange}
  countText={(count) => `${count} ${count === 1 ? 'session' : 'sessions'} on this page`}
  key={(session) => session.session_id}
  label="Session results"
  pagesLabel="Session pages"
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
  failureFallback="Session summaries are unavailable."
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
      <ErrorCountBadge errorCount={session.error_count} />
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

  {#snippet mobileHeading(session)}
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
    <ErrorCountBadge errorCount={session.error_count} />
  {/snippet}

  {#snippet mobileFacts(session)}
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
  {/snippet}

  {#snippet mobileActions(session)}
    <a
      class="button button-secondary"
      href={sessionHref(session.session_id)}
      aria-label={`Open timeline for session ${session.session_id}`}
    >
      Open timeline
    </a>
  {/snippet}
</HistoryResultsShell>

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
</style>
