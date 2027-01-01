<script lang="ts">
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import LiveRefreshControl, { type LiveRefreshIntervalOption } from '#lib/components/LiveRefreshControl.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { formatDurationMs } from '#lib/components/waterfall/waterfallTree.js';
  import { resolve } from '$app/paths';
  import { errorMessage, type CursorPage } from '#lib/management/http.js';
  import { cursorPaginationProps } from '#lib/listing/pagination.js';
  import { formatCost, formatDate, formatInteger, stateTitle } from '#lib/format.js';
  import {
    requestSearch,
    traceWaterfallSearch,
    type RequestListState
  } from '#lib/features/usage/history/requestListState.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { RequestPollInterval, TraceListItem } from '#lib/domain/requests/api.js';

  const POLL_OPTIONS: readonly LiveRefreshIntervalOption[] = [
    { value: false, label: 'Off' },
    { value: 10_000, label: '10s' },
    { value: 30_000, label: '30s' }
  ];

  let {
    traces,
    listState,
    queryProblem,
    pollInterval,
    onPollChange
  }: {
    traces: CreateQueryResult<CursorPage<TraceListItem>>;
    listState: RequestListState;
    queryProblem: string | null;
    pollInterval: RequestPollInterval;
    onPollChange: (interval: RequestPollInterval) => void;
  } = $props();

  const empty = $derived(traces.data?.items.length === 0 && listState.history.length === 0);
  const resultsShown = $derived(!traces.isPending && !traces.isError && !empty);
  const pollPaused = $derived(pollInterval !== false && Boolean(listState.cursor));

  async function refresh() {
    await traces.refetch();
  }

  function handlePollChange(interval: number | false) {
    if (interval === 10_000 || interval === 30_000) onPollChange(interval);
    else onPollChange(false);
  }

  function shortTraceId(traceId: string): string {
    if (traceId.length <= 16) return traceId;
    return `${traceId.slice(0, 8)}…${traceId.slice(-4)}`;
  }

  function traceHref(traceId: string): string {
    const search = traceWaterfallSearch({
      projectId: listState.applied.project_id,
      returnSearch: requestSearch(listState.applied)
    });
    return resolve(`traces/${encodeURIComponent(traceId)}${search ? `?${search}` : ''}`);
  }

  function errorBadgeLabel(count: number): string {
    return count === 1 ? '1 error' : `${formatInteger(count)} errors`;
  }

  function countsSummary(trace: TraceListItem): string {
    const spans = `${formatInteger(trace.span_count)} ${trace.span_count === 1 ? 'span' : 'spans'}`;
    const reqs = `${formatInteger(trace.request_count)} ${trace.request_count === 1 ? 'req' : 'reqs'}`;
    return `${spans} · ${reqs}`;
  }
</script>

{#snippet routeMeta(trace: TraceListItem)}
  {#if trace.primary_route}
    <strong>{trace.primary_route}</strong>
    {#if trace.primary_operation}
      <small>{stateTitle(trace.primary_operation)}</small>
    {/if}
  {:else}
    <strong>OTLP trace</strong>
    {#if trace.primary_operation}
      <small>{stateTitle(trace.primary_operation)}</small>
    {/if}
  {/if}
{/snippet}

{#snippet statusCell(trace: TraceListItem)}
  {#if trace.error_count > 0}
    <StatusBadge tone="danger" label={errorBadgeLabel(trace.error_count)} />
  {:else}
    <StatusBadge tone="success" label="OK" />
  {/if}
{/snippet}

{#snippet costCell(trace: TraceListItem)}
  <span class:unpriced={trace.unpriced}>
    {trace.estimated_cost == null ? '—' : formatCost(trace.estimated_cost, trace.currency)}
  </span>
{/snippet}

{#if !queryProblem}
  <div class="toolbar">
    <p class="muted" aria-live="polite">
      {#if traces.data}
        {traces.data.items.length} {traces.data.items.length === 1 ? 'trace' : 'traces'} on this page
      {/if}
    </p>
    <div class="page-actions">
      <LiveRefreshControl
        small
        intervalOptions={POLL_OPTIONS}
        selectedInterval={pollInterval}
        onIntervalChange={handlePollChange}
        pauseReason={pollPaused ? 'Live paused on older page' : undefined}
        refreshing={traces.isFetching}
        lastUpdatedAt={traces.dataUpdatedAt}
        onRefresh={refresh}
      />
    </div>
  </div>

  <div class="desktop-results">
    <QueryTable
      query={traces}
      rows={traces.data?.items}
      key={(trace) => trace.trace_id}
      label="Trace results"
      loading="Loading traces…"
      columns={[
        'Trace ID',
        'Latest activity',
        'Route / operation',
        'Spans / Requests',
        'Status',
        { label: 'Wall duration', num: true },
        { label: 'Tokens', num: true },
        { label: 'Cost', num: true },
        { label: 'Waterfall', hidden: true }
      ]}
      caption="Grouped traces, most recent activity first"
      emptyTitle="No matching traces"
      emptyText="Adjust the filters above or send traced traffic through a gateway route or OTLP collector to browse traces."
      emptyWhen={empty}
      failure={errorMessage(traces.error, 'Trace summaries are unavailable.')}
      retryLabel="Try again"
      busy={traces.isPlaceholderData}
    >
      {#snippet row(trace)}
        <td>
          <a class="trace-id-link mono" href={traceHref(trace.trace_id)} aria-label={`Inspect trace ${trace.trace_id}`}>
            {shortTraceId(trace.trace_id)}
          </a>
        </td>
        <td>{formatDate(trace.latest_activity_at)}</td>
        <td>
          {@render routeMeta(trace)}
        </td>
        <td class="counts-cell">{countsSummary(trace)}</td>
        <td>
          {@render statusCell(trace)}
        </td>
        <td class="num mono">
          {trace.total_duration_ms == null ? '—' : formatDurationMs(trace.total_duration_ms)}
        </td>
        <td class="num mono">
          {formatInteger(trace.input_tokens)} in / {formatInteger(trace.output_tokens)} out
          {#if trace.cached_input_tokens > 0}
            <small>{formatInteger(trace.cached_input_tokens)} cached</small>
          {/if}
        </td>
        <td class="num mono">
          {@render costCell(trace)}
        </td>
        <td>
          <a
            class="table-link"
            href={traceHref(trace.trace_id)}
            aria-label={`Open waterfall for trace ${trace.trace_id}`}
          >
            Waterfall
          </a>
        </td>
      {/snippet}
    </QueryTable>
  </div>

  {#if resultsShown}
    <ul class="mobile-results" aria-label="Trace results">
      {#each traces.data?.items ?? [] as trace (trace.trace_id)}
        <li class="card">
          <div class="mobile-result-heading">
            <div>
              <strong class="mono">{shortTraceId(trace.trace_id)}</strong>
              <small>
                {trace.primary_route ?? 'OTLP trace'}
                {#if trace.primary_operation}
                  · {stateTitle(trace.primary_operation)}
                {/if}
              </small>
            </div>
            {@render statusCell(trace)}
          </div>
          <dl class="fact-grid fact-grid-2">
            <div>
              <dt>Latest activity</dt>
              <dd>{formatDate(trace.latest_activity_at)}</dd>
            </div>
            <div>
              <dt>Spans / Requests</dt>
              <dd>{countsSummary(trace)}</dd>
            </div>
            <div>
              <dt>Wall duration</dt>
              <dd class="mono">
                {trace.total_duration_ms == null ? '—' : formatDurationMs(trace.total_duration_ms)}
              </dd>
            </div>
            <div>
              <dt>Tokens</dt>
              <dd class="mono">
                {formatInteger(trace.input_tokens)} in / {formatInteger(trace.output_tokens)} out
              </dd>
            </div>
            <div>
              <dt>Cost</dt>
              <dd class="mono">
                {@render costCell(trace)}
              </dd>
            </div>
          </dl>
          <div class="mobile-card-actions">
            <a
              class="button button-secondary"
              href={traceHref(trace.trace_id)}
              aria-label={`Open waterfall for trace ${trace.trace_id}`}
            >
              Open waterfall
            </a>
          </div>
        </li>
      {/each}
    </ul>
    <CursorPagination
      {...cursorPaginationProps(listState, traces.isPlaceholderData ? null : traces.data?.nextCursor)}
      label="Trace pages"
    />
  {/if}
{/if}

<style>
  .trace-id-link {
    color: var(--foreground);
    text-decoration: none;
    white-space: nowrap;
  }
  .trace-id-link:hover {
    text-decoration: underline;
    text-underline-offset: 0.15em;
  }
  .counts-cell {
    white-space: nowrap;
    font-variant-numeric: tabular-nums;
    color: var(--foreground-muted);
  }
  .table-link {
    white-space: nowrap;
  }
  td strong,
  td small {
    display: block;
  }
  td small {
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
