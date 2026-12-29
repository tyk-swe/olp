<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import type { UsageTelemetryPoint } from '#lib/domain/usage/api.js';
  import UsageChart from '#lib/features/usage/reports/UsageChart.svelte';
  import type { UsageChartMetric } from '#lib/features/usage/reports/usageState.js';
  import { formatCompact, formatLatency, formatPercent } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { ToolCallAnalytics, ToolCallBreakdown, ToolCallBreakdownItem } from './activityApi.js';

  type BreakdownMode = 'server' | 'tool_alias';

  const CHART_METRICS = ['requests', 'latency', 'error_rate'] as const;
  const BREAKDOWN_MODES = [
    { value: 'server', label: 'Top servers' },
    { value: 'tool_alias', label: 'Top tools' }
  ] as const;

  let {
    analytics,
    breakdown,
    breakdownDimension,
    onBreakdownDimensionChange,
    granularity,
    windowStart,
    windowEnd,
    windowLabel,
    onFilterServer,
    onFilterToolAlias
  }: {
    analytics: CreateQueryResult<ToolCallAnalytics>;
    breakdown: CreateQueryResult<ToolCallBreakdown>;
    breakdownDimension: BreakdownMode;
    onBreakdownDimensionChange: (dimension: BreakdownMode) => void;
    granularity: 'hour' | 'day';
    windowStart: string;
    windowEnd: string;
    windowLabel: string;
    onFilterServer: (serverID: string) => void;
    onFilterToolAlias: (toolAlias: string) => void;
  } = $props();

  let chartMetric = $state<UsageChartMetric>('latency');

  const summary = $derived(analytics.data?.summary);
  const analyticsPoints = $derived(analytics.data?.items ?? []);

  // Keep the distance between time buckets accurate even during quiet periods.
  const toolCallPoints = $derived.by<UsageTelemetryPoint[]>(() => {
    if (!analyticsPoints.length) return [];
    const step = granularity === 'day' ? 86_400_000 : 3_600_000;
    const first = Math.floor(Date.parse(windowStart) / step) * step;
    const end = Date.parse(windowEnd);
    const byBucket = new Map(analyticsPoints.map((point) => [Date.parse(point.bucket), point]));
    const points: UsageTelemetryPoint[] = [];
    for (let at = first; at < end; at += step) {
      const point = byBucket.get(at);
      points.push({
        bucket: new Date(at).toISOString(),
        request_count: point?.call_count ?? 0,
        error_count: point?.error_count ?? 0,
        error_rate: point?.error_rate ?? 0,
        mean_latency_ms: point?.mean_latency_ms ?? null,
        p50_latency_ms: point?.p50_latency_ms ?? null,
        p95_latency_ms: point?.p95_latency_ms ?? null,
        p95_ttft_ms: null,
        mean_output_tps: null
      });
    }
    return points;
  });

  const sortedBreakdownItems = $derived.by<ToolCallBreakdownItem[]>(() => {
    const items = [...(breakdown.data?.items ?? [])];
    if (breakdownDimension === 'tool_alias') {
      items.sort((a, b) => (b.p95_latency_ms ?? -1) - (a.p95_latency_ms ?? -1) || b.call_count - a.call_count);
    } else {
      items.sort((a, b) => b.error_count - a.error_count || b.call_count - a.call_count);
    }
    return items;
  });

  function breakdownDisplayName(item: ToolCallBreakdownItem): string {
    return item.label || item.dimension;
  }

  function applyBreakdownFilter(item: ToolCallBreakdownItem) {
    if (breakdownDimension === 'server') {
      onFilterServer(item.dimension);
    } else {
      onFilterToolAlias(item.dimension);
    }
  }
</script>

<section class="mcp-analytics" aria-label="MCP tool call analytics overview">
  {#if analytics.isPending && !summary}
    <div class="card">
      <Skeleton label="Loading MCP tool call analytics…" rows={2} />
    </div>
  {:else}
    {#if analytics.isError}
      <div class="analytics-callout">
        <Callout tone="danger">
          {#if summary}
            MCP analytics could not be refreshed. {errorMessage(analytics.error, 'Showing previous values.')}
          {:else}
            {errorMessage(analytics.error, 'MCP analytics could not be loaded.')}
          {/if}
          {#snippet actions()}
            <Button
              small
              busy={Boolean(analytics.isFetching)}
              onclick={() => analytics.refetch()}
              srContext="MCP tool call analytics"
            >
              Try again
            </Button>
          {/snippet}
        </Callout>
      </div>
    {/if}

    {#if summary || !analytics.isError}
      <div class="metric-grid" role="region" aria-label="MCP tool call KPIs">
        <article class="card metric-card">
          <p>Total calls</p>
          <strong>{summary ? formatCompact(summary.call_count) : '—'}</strong>
          <small>{windowLabel}</small>
        </article>
        <article class="card metric-card">
          <p>Error rate</p>
          <strong>{summary && summary.call_count > 0 ? formatPercent(summary.error_rate) : '—'}</strong>
          {#if summary}
            <small>{formatCompact(summary.error_count)} errors of {formatCompact(summary.call_count)} calls</small>
          {/if}
        </article>
        <article class="card metric-card">
          <p>p50 latency</p>
          <strong>{summary ? formatLatency(summary.p50_latency_ms) : '—'}</strong>
          {#if summary}
            <small>mean {formatLatency(summary.mean_latency_ms)}</small>
          {/if}
        </article>
        <article class="card metric-card">
          <p>p95 latency</p>
          <strong>{summary ? formatLatency(summary.p95_latency_ms) : '—'}</strong>
          <small>Completed calls</small>
        </article>
      </div>
    {/if}
  {/if}

  {#if summary}
    <UsageChart
      points={[]}
      {toolCallPoints}
      metric={chartMetric}
      metrics={CHART_METRICS}
      {granularity}
      onMetricChange={(next) => (chartMetric = next)}
    />
  {/if}
  <section class="section" aria-labelledby="mcp-breakdown-title">
    <div class="breakdown-header">
      <h2 id="mcp-breakdown-title">
        {breakdownDimension === 'server' ? 'Top servers' : 'Top tools'}
      </h2>
      <SegmentedRadioGroup
        label="Breakdown dimension"
        name="mcp-breakdown-dimension"
        value={breakdownDimension}
        items={BREAKDOWN_MODES}
        hideLabel
        onChange={(next) => onBreakdownDimensionChange(next as BreakdownMode)}
      />
    </div>
    <QueryTable
      query={breakdown}
      rows={sortedBreakdownItems}
      key={(item) => item.dimension}
      label={breakdownDimension === 'server' ? 'Top MCP servers' : 'Top MCP tools'}
      loading="Loading MCP breakdown…"
      emptyTitle="No MCP tool call metrics in this window"
      emptyText="Tool calls recorded within the selected time range will appear in this breakdown."
      columns={[
        breakdownDimension === 'server' ? 'Server' : 'Tool alias',
        { label: 'Calls', num: true },
        { label: 'Errors', num: true },
        { label: 'Error rate', num: true },
        { label: 'p50 latency', num: true },
        { label: 'p95 latency', num: true },
        { label: 'Action', num: true }
      ]}
    >
      {#snippet row(item)}
        <td>
          {#if breakdownDimension === 'tool_alias'}
            <code>{breakdownDisplayName(item)}</code>
          {:else}
            {breakdownDisplayName(item)}
          {/if}
        </td>
        <td class="num">{formatCompact(item.call_count)}</td>
        <td class="num">{formatCompact(item.error_count)}</td>
        <td class="num">{item.call_count > 0 ? formatPercent(item.error_rate) : '—'}</td>
        <td class="num">{formatLatency(item.p50_latency_ms)}</td>
        <td class="num">{formatLatency(item.p95_latency_ms)}</td>
        <td class="num">
          <Button small onclick={() => applyBreakdownFilter(item)} srContext={breakdownDisplayName(item)}>
            Filter calls
          </Button>
        </td>
      {/snippet}
    </QueryTable>
  </section>
</section>

<style>
  .mcp-analytics {
    margin-bottom: 1.5rem;
  }
  .analytics-callout {
    margin-bottom: 1rem;
  }
  .breakdown-header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem 1rem;
    margin-bottom: 0.75rem;
  }
  .breakdown-header h2 {
    margin: 0;
  }
</style>
