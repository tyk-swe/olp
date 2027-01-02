<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { formatDurationMs } from '#lib/components/waterfall/waterfallTree.js';
  import {
    requestQueries,
    type RequestFilters,
    type RequestListItem,
    type RequestPollInterval,
    type SessionSummaryFilters
  } from '#lib/domain/requests/api.js';
  import { formatCost, formatInteger } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';

  let {
    items,
    sessionId,
    applied = {},
    pollInterval = false,
    backHref,
    onClear,
    maxLatencyMs = $bindable<number | null>(null)
  }: {
    items: RequestListItem[];
    sessionId: string;
    applied?: Omit<RequestFilters, 'cursor'>;
    pollInterval?: RequestPollInterval;
    backHref?: string;
    onClear?: () => void;
    maxLatencyMs?: number | null;
  } = $props();

  const summaryFilters = $derived<SessionSummaryFilters>({
    route: applied.route,
    provider_id: applied.provider_id,
    model: applied.model,
    api_key_id: applied.api_key_id,
    operation: applied.operation,
    status_code: applied.status_code,
    status_class: applied.status_class,
    trace_id: applied.trace_id,
    request_id: applied.request_id,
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
    feedback_max: applied.feedback_max,
    search: applied.search,
    has_payload: applied.has_payload,
    guardrail_id: applied.guardrail_id,
    guardrail_outcome: applied.guardrail_outcome
  });

  const summary = createQuery(() => ({
    ...requestQueries.sessionSummary(sessionId, summaryFilters),
    refetchInterval: pollInterval,
    refetchIntervalInBackground: false,
    enabled: Boolean(sessionId)
  }));

  $effect(() => {
    maxLatencyMs = summary.data?.max_latency_ms ?? null;
  });

  export function refresh() {
    void summary.refetch();
  }
</script>

<section class="card session-strip" aria-label="Session summary">
  <div class="session-identity">
    <span class="session-label">Session</span>
    <span class="session-id mono">{sessionId}</span>
  </div>

  <div class="session-metrics">
    {#if summary.isPending}
      <Skeleton inline label="Loading session summary…" />
    {:else if summary.isError}
      <Callout tone="warning">
        {errorMessage(summary.error, 'Session rollup summary is unavailable.')}
        {#snippet actions()}
          <Button small busy={summary.isFetching} onclick={refresh}>Try again</Button>
        {/snippet}
      </Callout>
    {:else if summary.data}
      {@const totals = summary.data}
      <div class="session-rollup mono">
        <span>
          {`${formatInteger(totals.request_count)} ${totals.request_count === 1 ? 'request' : 'requests'}`}
        </span>
        <span class="sep" aria-hidden="true">·</span>
        <span class:error-count={totals.error_count > 0}>
          {totals.error_count > 0
            ? `${formatInteger(totals.error_count)} ${totals.error_count === 1 ? 'error' : 'errors'}`
            : '0 errors'}
        </span>
        <span class="sep" aria-hidden="true">·</span>
        <span>Total {formatDurationMs(totals.total_latency_ms)}</span>
        {#if totals.avg_latency_ms != null}
          <span class="sep" aria-hidden="true">·</span>
          <span>Avg {formatDurationMs(totals.avg_latency_ms)}</span>
        {/if}
        <span class="sep" aria-hidden="true">·</span>
        <span>{formatInteger(totals.input_tokens)} in / {formatInteger(totals.output_tokens)} out</span>
        <span class="sep" aria-hidden="true">·</span>
        <strong class="session-cost">
          {totals.estimated_cost == null ? '—' : formatCost(totals.estimated_cost, totals.currency)}
        </strong>
      </div>
      {#if totals.request_count > items.length}
        <span class="muted page-scope">
          Showing {formatInteger(items.length)} of {formatInteger(totals.request_count)}
        </span>
      {/if}
    {/if}
  </div>

  {#if backHref || onClear}
    <div class="session-actions">
      {#if backHref}
        <a class="button button-secondary button-sm" href={backHref}>Back to sessions</a>
      {/if}
      {#if onClear}
        <Button small onclick={onClear}>Clear session</Button>
      {/if}
    </div>
  {/if}
</section>

<style>
  .session-strip {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem 1rem;
    margin-top: var(--space);
    padding: 0.625rem 1rem;
    background: var(--surface-subtle);
  }
  .session-identity {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    min-width: 0;
  }
  .session-label {
    font-size: var(--text-caption);
    font-weight: 500;
    color: var(--foreground);
  }
  .session-id {
    font-size: var(--text-caption);
    font-weight: 500;
    padding: 0.125rem 0.4rem;
    border-radius: var(--radius-item);
    border: 1px solid var(--border);
    background: var(--surface);
    color: var(--foreground);
    overflow-wrap: anywhere;
  }
  .session-metrics {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.35rem 0.75rem;
    flex: 1 1 auto;
    justify-content: center;
    min-width: 0;
  }
  .session-rollup {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.25rem 0.45rem;
    font-size: var(--text-caption);
    color: var(--foreground-muted);
  }
  .sep {
    opacity: 0.55;
  }
  .error-count {
    color: var(--danger);
    font-weight: 500;
  }
  .session-cost {
    color: var(--foreground);
    font-weight: 600;
  }
  .page-scope {
    font-size: var(--text-caption);
    white-space: nowrap;
  }
  .session-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
    flex: 0 0 auto;
  }
  @media (max-width: 48rem) {
    .session-metrics {
      justify-content: flex-start;
    }
  }
</style>
