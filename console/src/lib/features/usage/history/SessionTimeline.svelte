<script lang="ts">
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import { createQuery } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { formatDurationMs } from '#lib/components/waterfall/waterfallTree.js';
  import {
    requestQueries,
    type RequestFilters,
    type RequestListItem,
    type RequestPollInterval,
    type SessionSummaryFilters
  } from '#lib/domain/requests/api.js';
  import { formatCost, formatDate, formatInteger, stateTitle, statusLabel, statusTone } from '#lib/format.js';
  import { timeOrder } from '#lib/listing/filters.js';
  import { errorMessage } from '#lib/management/http.js';

  let {
    items,
    sessionId,
    applied = {},
    pollInterval = false
  }: {
    items: RequestListItem[];
    sessionId: string;
    applied?: Omit<RequestFilters, 'cursor'>;
    pollInterval?: RequestPollInterval;
  } = $props();

  const summaryFilters = $derived<SessionSummaryFilters>({
    route: applied.route,
    provider_id: applied.provider_id,
    model: applied.model,
    api_key_id: applied.api_key_id,
    operation: applied.operation,
    status_code: applied.status_code,
    status_class: applied.status_class,
    error_class: applied.error_class,
    started_after: applied.started_after,
    started_before: applied.started_before,
    project_id: applied.project_id,
    cache_result: applied.cache_result,
    attribution_key: applied.attribution_key,
    attribution_value: applied.attribution_value,
    attribution: applied.attribution,
    attribution_match: applied.attribution_match,
    has_feedback: applied.has_feedback,
    feedback_min: applied.feedback_min,
    feedback_max: applied.feedback_max
  });

  const summary = createQuery(() => ({
    ...requestQueries.sessionSummary(sessionId, summaryFilters),
    refetchInterval: pollInterval,
    refetchIntervalInBackground: false,
    enabled: Boolean(sessionId)
  }));

  export function refresh() {
    void summary.refetch();
  }

  const sessionItems = $derived(
    [...items].sort((a, b) =>
      timeOrder(a.started_at) < timeOrder(b.started_at)
        ? -1
        : timeOrder(a.started_at) > timeOrder(b.started_at)
          ? 1
          : a.id < b.id
            ? -1
            : 1
    )
  );

  const maxLatencyMs = $derived.by(() => {
    const summaryMax = summary.data?.max_latency_ms ?? 0;
    const pageMax = sessionItems.reduce((acc, item) => Math.max(acc, item.total_latency_ms ?? 0), 0);
    return Math.max(summaryMax, pageMax, 1);
  });

  function latencyBarWidth(latencyMs: number | null | undefined): number {
    if (latencyMs == null || latencyMs <= 0) return 2;
    return Math.min(100, Math.max(2, (latencyMs / maxLatencyMs) * 100));
  }

  function isRequestError(item: RequestListItem): boolean {
    return Boolean(item.error_class) || (item.status_code != null && item.status_code >= 400);
  }
</script>

<section class="card session-card" aria-labelledby="session-heading">
  <div class="session-header">
    <h2 id="session-heading">
      Session timeline <small class="mono">{sessionId}</small>
    </h2>
    {#if summary.data && summary.data.request_count > sessionItems.length}
      <span class="muted page-scope">
        Showing {formatInteger(sessionItems.length)} of {formatInteger(summary.data.request_count)} session requests on this
        page
      </span>
    {/if}
  </div>

  {#if summary.isPending}
    <Skeleton inline label="Loading session summary…" />
  {:else if summary.isError}
    <Callout tone="warning">
      {errorMessage(summary.error, 'Session rollup summary is unavailable.')}
    </Callout>
  {:else if summary.data}
    {@const totals = summary.data}
    <section class="rollup-grid" aria-label="Session rollup totals">
      <article class="rollup-metric">
        <p>Requests</p>
        <strong>{formatInteger(totals.request_count)}</strong>
        {#if totals.error_count > 0}
          <small class="error-count">
            {`${formatInteger(totals.error_count)} ${totals.error_count === 1 ? 'error' : 'errors'}`}
          </small>
        {:else}
          <small>No errors</small>
        {/if}
      </article>
      <article class="rollup-metric">
        <p>Total latency</p>
        <strong>{formatDurationMs(totals.total_latency_ms)}</strong>
        <small>
          {#if totals.avg_latency_ms != null}Avg {formatDurationMs(totals.avg_latency_ms)}{/if}
          {#if totals.wall_duration_ms != null}
            · Span {formatDurationMs(totals.wall_duration_ms)}
          {/if}
        </small>
      </article>
      <article class="rollup-metric">
        <p>Tokens</p>
        <strong>{formatInteger(totals.input_tokens)} in / {formatInteger(totals.output_tokens)} out</strong>
        {#if totals.cached_input_tokens > 0 || totals.cache_write_input_tokens > 0}
          <small>
            {formatInteger(totals.cached_input_tokens)} cached · {formatInteger(totals.cache_write_input_tokens)} write
          </small>
        {/if}
      </article>
      <article class="rollup-metric">
        <p>Estimated cost</p>
        <strong>
          {totals.estimated_cost == null ? '—' : formatCost(totals.estimated_cost, totals.currency)}
        </strong>
        {#if totals.charge != null}
          <small>Charge {formatCost(totals.charge, totals.currency)}</small>
        {:else if totals.unpriced_count > 0}
          <small>{formatInteger(totals.unpriced_count)} unpriced</small>
        {/if}
      </article>
    </section>
  {/if}

  {#if sessionItems.length}
    <ol class="session-list" aria-label="Session requests">
      {#each sessionItems as request (request.id)}
        <li class="session-row" class:session-row-error={isRequestError(request)}>
          <div class="row-meta">
            <time class="mono" datetime={request.started_at}>
              {formatDate(request.started_at)}
            </time>
            <span class="row-route">
              <strong>{request.route}</strong> · {stateTitle(request.operation)}
            </span>
            <StatusBadge
              tone={statusTone(request.status_code, request.error_class)}
              label={statusLabel(request.status_code, request.error_class)}
            />
          </div>
          <div class="row-bar">
            <div class="latency-track" aria-hidden="true">
              <div
                class="latency-fill"
                class:latency-fill-error={isRequestError(request)}
                style={`width: ${latencyBarWidth(request.total_latency_ms)}%`}
              ></div>
            </div>
            <span class="mono latency-label">{formatDurationMs(request.total_latency_ms)}</span>
          </div>
          <div class="row-links">
            {#if request.trace_id}
              <a
                class="table-link"
                href={resolve(`traces/${encodeURIComponent(request.trace_id)}`)}
                aria-label={`Open trace waterfall for request ${request.id}`}
              >
                Trace
              </a>
            {/if}
            <a
              class="table-link"
              href={resolve(`requests/${request.id}${page.url.search}`)}
              aria-label={`View request ${request.id}`}
            >
              View
            </a>
          </div>
        </li>
      {/each}
    </ol>
  {:else}
    <p class="section-help">No requests on this page.</p>
  {/if}
</section>

<style>
  .session-card {
    display: grid;
    gap: 0.875rem;
    margin-top: var(--space);
    padding: var(--pad-card);
  }
  .session-header {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    justify-content: space-between;
    gap: 0.5rem;
  }
  .page-scope {
    font-size: var(--text-caption);
  }
  .rollup-grid {
    display: grid;
    grid-template-columns: repeat(4, minmax(0, 1fr));
    gap: 0.75rem;
  }
  .rollup-metric {
    padding: 0.65rem 0.75rem;
    border-radius: var(--radius-card);
    border: 1px solid var(--border-hairline);
    background: var(--surface-subtle);
    min-width: 0;
  }
  .rollup-metric p {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .rollup-metric strong {
    display: block;
    margin-top: 0.2rem;
    font-size: var(--text-body);
    overflow-wrap: anywhere;
  }
  .rollup-metric small {
    display: block;
    margin-top: 0.15rem;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .rollup-metric small.error-count {
    color: var(--danger);
  }
  .session-list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.4rem;
    font-size: var(--text-body-sm);
  }
  .session-row {
    display: grid;
    grid-template-columns: minmax(14rem, 1.8fr) minmax(10rem, 1.4fr) auto;
    align-items: center;
    gap: 0.75rem;
    padding: 0.45rem 0.65rem;
    border-radius: var(--radius-item);
    border: 1px solid var(--border-hairline);
  }
  .session-row-error {
    background: var(--danger-soft);
  }
  .row-meta {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
    min-width: 0;
  }
  .row-meta time {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .row-route {
    overflow-wrap: anywhere;
  }
  .row-bar {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    min-width: 0;
  }
  .latency-track {
    flex: 1 1 auto;
    height: 0.55rem;
    border-radius: var(--radius-item);
    background: var(--surface-subtle);
    overflow: hidden;
  }
  .latency-fill {
    height: 100%;
    border-radius: var(--radius-item);
    background: var(--chart);
  }
  .latency-fill-error {
    background: var(--danger);
  }
  .latency-label {
    flex: 0 0 auto;
    min-width: 4.5rem;
    text-align: right;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .row-links {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    white-space: nowrap;
  }
  .session-card small {
    overflow-wrap: anywhere;
  }
  @media (max-width: 60rem) {
    .rollup-grid {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
    .session-row {
      grid-template-columns: 1fr;
      gap: 0.4rem;
    }
  }
  @media (max-width: 36rem) {
    .rollup-grid {
      grid-template-columns: 1fr;
    }
  }
</style>
