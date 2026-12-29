<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import type { UsageFeedbackPoint, UsagePoint, UsageTelemetryPoint } from '#lib/domain/usage/api.js';
  import { formatBudget, formatCompact, formatLatency, formatPercent } from '#lib/format.js';
  import { formatFeedbackScore } from './feedbackPresentation.js';
  import { usagePointTokens } from './usageChart.js';
  import { usageBucketRequestsHref } from './usageLinks.js';
  import type { UsageChartMetric, UsageState } from './usageState.js';

  let {
    points,
    telemetryPoints = [],
    toolCalls = false,
    feedbackPoints = [],
    metric = 'requests',
    granularity = 'hour',
    applied,
    canViewRequests = false,
    bucketLabel
  }: {
    points: UsagePoint[];
    telemetryPoints?: UsageTelemetryPoint[];
    toolCalls?: boolean;
    feedbackPoints?: UsageFeedbackPoint[];
    metric?: UsageChartMetric;
    granularity?: 'hour' | 'day';
    applied?: UsageState;
    canViewRequests?: boolean;
    bucketLabel: (value: string | null | undefined) => string;
  } = $props();

  const isTelemetry = $derived(toolCalls || metric === 'latency' || metric === 'error_rate');
  const isFeedback = $derived(metric === 'feedback');
  const showActions = $derived(Boolean(applied && canViewRequests));
</script>

<Advanced label="View chart data">
  {#if isFeedback}
    <QueryTable
      emptyText="Choose an interval with rated requests."
      rows={feedbackPoints}
      key={(point) => point.bucket}
      label="Chart data table"
      caption="Exact weighted feedback values shown in the time-series chart"
      columns={[
        'Bucket',
        { label: 'Weighted score', num: true },
        { label: 'Rated requests', num: true },
        { label: 'Feedback entries', num: true },
        ...(showActions ? [{ label: 'Actions', num: true }] : [])
      ]}
    >
      {#snippet row(point)}
        <td>{bucketLabel(point.bucket)}</td>
        <td class="num">{formatFeedbackScore(point.weighted_score)}</td>
        <td class="num">{point.rated_request_count}</td>
        <td class="num">{point.feedback_count}</td>
        {#if showActions && applied}
          <td class="num">
            <a
              class="requests-link"
              aria-label={`View rated requests for ${bucketLabel(point.bucket)}`}
              href={usageBucketRequestsHref(point.bucket, granularity, applied, { ratedOnly: true })}
            >
              View rated requests
            </a>
          </td>
        {/if}
      {/snippet}
    </QueryTable>
  {:else if isTelemetry}
    <QueryTable
      emptyText="Choose an interval with retained request telemetry."
      rows={telemetryPoints}
      key={(point) => point.bucket}
      label="Chart data table"
      caption="Exact latency and error telemetry values shown in the time-series chart"
      columns={[
        'Bucket',
        { label: toolCalls ? 'Calls' : 'Requests', num: true },
        { label: 'Errors', num: true },
        { label: 'Error rate', num: true },
        { label: 'Mean latency', num: true },
        { label: 'p50 latency', num: true },
        { label: 'p95 latency', num: true },
        ...(toolCalls ? [] : [{ label: 'p95 TTFT', num: true }]),
        ...(showActions ? [{ label: 'Actions', num: true }] : [])
      ]}
    >
      {#snippet row(point)}
        <td>{bucketLabel(point.bucket)}</td>
        <td class="num">{point.request_count}</td>
        <td class="num">{point.error_count}</td>
        <td class="num">{point.request_count > 0 ? formatPercent(point.error_rate) : '—'}</td>
        <td class="num">{formatLatency(point.mean_latency_ms)}</td>
        <td class="num">{formatLatency(point.p50_latency_ms)}</td>
        <td class="num">{formatLatency(point.p95_latency_ms)}</td>
        {#if !toolCalls}<td class="num">{formatLatency(point.p95_ttft_ms)}</td>{/if}
        {#if showActions && applied}
          <td class="num">
            <a
              class="requests-link"
              aria-label={`${metric === 'error_rate' ? 'View errors' : 'View requests'} for ${bucketLabel(point.bucket)}`}
              href={usageBucketRequestsHref(point.bucket, granularity, applied, {
                errorsOnly: metric === 'error_rate'
              })}
            >
              {metric === 'error_rate' ? 'View errors' : 'View requests'}
            </a>
          </td>
        {/if}
      {/snippet}
    </QueryTable>
  {:else}
    <QueryTable
      emptyText="Choose an interval with recorded activity."
      rows={points}
      key={(point) => point.bucket}
      label="Chart data table"
      caption="Exact usage values shown in the time-series chart"
      columns={[
        'Bucket',
        { label: 'Requests', num: true },
        { label: 'Total tokens', num: true },
        { label: 'Input tokens', num: true },
        { label: 'Cached input', num: true },
        { label: 'Cache write', num: true },
        { label: 'Output tokens', num: true },
        { label: 'Estimated cost', num: true },
        'Status',
        ...(showActions ? [{ label: 'Actions', num: true }] : [])
      ]}
    >
      {#snippet row(point)}
        <td>{bucketLabel(point.bucket)}</td>
        <td class="num">{point.request_count}</td>
        <td class="num">{formatCompact(usagePointTokens(point))}</td>
        <td class="num">{point.input_tokens}</td>
        <td class="num">{point.cached_input_tokens ?? '—'}</td>
        <td class="num">{point.cache_write_input_tokens ?? '—'}</td>
        <td class="num">{point.output_tokens}</td>
        <td class="num">
          {point.estimated_cost ? formatBudget(point.estimated_cost, point.currency) : 'Unpriced'}
        </td>
        <td>
          {point.incomplete_count > 0
            ? `${point.incomplete_count} incomplete`
            : point.unpriced_count > 0
              ? `${point.unpriced_count} unpriced`
              : 'Complete'}
        </td>
        {#if showActions && applied}
          <td class="num">
            <a
              class="requests-link"
              aria-label={`View requests for ${bucketLabel(point.bucket)}`}
              href={usageBucketRequestsHref(point.bucket, granularity, applied)}
            >
              View requests
            </a>
          </td>
        {/if}
      {/snippet}
    </QueryTable>
  {/if}
</Advanced>

<style>
  .requests-link {
    font-size: var(--text-control-sm);
    font-weight: 500;
    color: var(--foreground-muted);
    text-decoration: underline;
    text-decoration-color: var(--border-strong);
    text-underline-offset: 3px;
    white-space: nowrap;
  }
  @media (hover: hover) {
    .requests-link:hover {
      color: var(--foreground);
      text-decoration-color: currentColor;
    }
  }
</style>
