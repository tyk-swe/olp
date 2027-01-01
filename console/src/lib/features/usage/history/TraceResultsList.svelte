<script lang="ts">
  import ErrorCountBadge from './ErrorCountBadge.svelte';
  import HistoryResultsShell from './HistoryResultsShell.svelte';
  import { formatDurationMs } from '#lib/components/waterfall/waterfallTree.js';
  import { resolve } from '$app/paths';
  import type { CursorPage } from '#lib/management/http.js';
  import { formatCost, formatDate, formatInteger, stateTitle } from '#lib/format.js';
  import {
    requestSearch,
    traceWaterfallSearch,
    type RequestListState
  } from '#lib/features/usage/history/requestListState.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { RequestPollInterval, TraceListItem } from '#lib/domain/requests/api.js';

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

{#snippet costCell(trace: TraceListItem)}
  <span class:unpriced={trace.unpriced}>
    {trace.estimated_cost == null ? '—' : formatCost(trace.estimated_cost, trace.currency)}
  </span>
{/snippet}

<HistoryResultsShell
  query={traces}
  {listState}
  {queryProblem}
  {pollInterval}
  {onPollChange}
  countText={(count) => `${count} ${count === 1 ? 'trace' : 'traces'} on this page`}
  key={(trace) => trace.trace_id}
  label="Trace results"
  pagesLabel="Trace pages"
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
  failureFallback="Trace summaries are unavailable."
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
      <ErrorCountBadge errorCount={trace.error_count} />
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
      <a class="table-link" href={traceHref(trace.trace_id)} aria-label={`Open waterfall for trace ${trace.trace_id}`}>
        Waterfall
      </a>
    </td>
  {/snippet}

  {#snippet mobileHeading(trace)}
    <div>
      <strong class="mono">{shortTraceId(trace.trace_id)}</strong>
      <small>
        {trace.primary_route ?? 'OTLP trace'}
        {#if trace.primary_operation}
          · {stateTitle(trace.primary_operation)}
        {/if}
      </small>
    </div>
    <ErrorCountBadge errorCount={trace.error_count} />
  {/snippet}

  {#snippet mobileFacts(trace)}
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
  {/snippet}

  {#snippet mobileActions(trace)}
    <a
      class="button button-secondary"
      href={traceHref(trace.trace_id)}
      aria-label={`Open waterfall for trace ${trace.trace_id}`}
    >
      Open waterfall
    </a>
  {/snippet}
</HistoryResultsShell>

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
</style>
