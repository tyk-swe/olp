<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import type {
    UsageFeedback,
    UsageFeedbackPoint,
    UsagePoint,
    UsageTelemetry,
    UsageTelemetryPoint
  } from '#lib/domain/usage/api.js';
  import { formatFeedbackScore, mergeFeedbackBuckets } from './feedbackPresentation.js';
  import {
    buildMetricChart,
    nearestCoordinateIndex,
    stepBucketIndex,
    usagePointCost,
    usagePointTokens,
    type ChartScale,
    type MetricChartPoint
  } from './usageChart.js';
  import UsageChartTable from './UsageChartTable.svelte';
  import { usageBucketRequestsHref } from './usageLinks.js';
  import { formatCompact, formatCost, formatDate, formatDay, formatLatency, formatPercent } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { UsageChartMetric, UsageState } from './usageState.js';

  const METRIC_ITEMS = [
    { value: 'requests', label: 'Requests' },
    { value: 'cost', label: 'Estimated cost' },
    { value: 'tokens', label: 'Tokens' },
    { value: 'latency', label: 'Latency' },
    { value: 'error_rate', label: 'Error rate' },
    { value: 'feedback', label: 'Feedback' }
  ] as const;

  let {
    points,
    telemetry,
    feedback,
    metric = 'requests',
    metrics,
    toolCallPoints,
    granularity = 'hour',
    title,
    applied,
    onMetricChange
  }: {
    points: UsagePoint[];
    telemetry?: CreateQueryResult<UsageTelemetry>;
    feedback?: CreateQueryResult<UsageFeedback>;
    metric?: UsageChartMetric;
    metrics?: readonly UsageChartMetric[];
    toolCallPoints?: UsageTelemetryPoint[];
    granularity?: 'hour' | 'day';
    title?: string;
    applied?: UsageState;
    onMetricChange?: (metric: UsageChartMetric) => void;
  } = $props();

  const visibleMetricItems = $derived(
    (metrics?.length ? METRIC_ITEMS.filter((item) => metrics.includes(item.value)) : METRIC_ITEMS).map((item) =>
      toolCallPoints && item.value === 'requests' ? { ...item, label: 'Calls' } : item
    )
  );

  const role = useRole();
  const canViewRequests = $derived(role.allows('GET /api/v1/requests'));

  let localMetric = $derived<UsageChartMetric>(metric);

  const activeMetric = $derived(onMetricChange ? metric : localMetric);
  const isTelemetryMetric = $derived(
    Boolean(toolCallPoints) || activeMetric === 'latency' || activeMetric === 'error_rate'
  );
  const telemetryPoints = $derived<UsageTelemetryPoint[]>(toolCallPoints ?? telemetry?.data?.items ?? []);
  const isFeedbackMetric = $derived(activeMetric === 'feedback');
  const rawFeedbackPoints = $derived<UsageFeedbackPoint[]>(feedback?.data?.items ?? []);
  const feedbackPoints = $derived(mergeFeedbackBuckets(points, rawFeedbackPoints));
  const currency = $derived(points.find((point) => point.currency)?.currency ?? undefined);

  const chartTitle = $derived.by(() => {
    if (title) return title;
    const period = granularity === 'day' ? 'day' : 'hour';
    switch (activeMetric) {
      case 'cost':
        return `Estimated cost per ${period}`;
      case 'tokens':
        return `Tokens per ${period}`;
      case 'latency':
        return `p95 latency per ${period}`;
      case 'error_rate':
        return `Error rate per ${period}`;
      case 'feedback':
        return `Weighted feedback per ${period}`;
      default:
        return `${toolCallPoints ? 'Calls' : 'Requests'} per ${period}`;
    }
  });

  const chartScale = $derived<ChartScale>(
    activeMetric === 'cost'
      ? 'currency'
      : activeMetric === 'latency'
        ? 'latency'
        : activeMetric === 'error_rate'
          ? 'rate'
          : activeMetric === 'feedback'
            ? 'score'
            : 'count'
  );

  const seriesPoints = $derived.by<MetricChartPoint[]>(() => {
    if (isFeedbackMetric) {
      return feedbackPoints.map((point) => ({
        bucket: point.bucket,
        value: point.rated_request_count > 0 ? (point.weighted_score ?? null) : null
      }));
    }
    if (isTelemetryMetric) {
      return telemetryPoints.map((point) => ({
        bucket: point.bucket,
        value:
          activeMetric === 'requests'
            ? point.request_count
            : activeMetric === 'latency'
              ? (point.p95_latency_ms ?? null)
              : point.request_count > 0
                ? point.error_rate
                : null
      }));
    }
    return points.map((point) => ({
      bucket: point.bucket,
      value:
        activeMetric === 'cost'
          ? usagePointCost(point)
          : activeMetric === 'tokens'
            ? usagePointTokens(point)
            : point.request_count
    }));
  });

  let chartInteractive = $state<HTMLDivElement>();
  let chartContainer = $state<HTMLDivElement>();
  let chartScrubber = $state<HTMLInputElement>();
  let chartWidth = $state(640);
  let chartHeight = $state(260);
  let activeIndex = $state<number | null>(null);
  let pointerInside = false;

  $effect(() => {
    void seriesPoints;
    void activeMetric;
    activeIndex = null;
  });

  $effect(() => {
    if (!chartInteractive) pointerInside = false;
  });

  $effect(() => {
    const node = chartContainer;
    if (!node || typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(([entry]) => {
      const { width, height } = entry.contentRect;
      if (width > 0) chartWidth = Math.max(280, Math.round(width));
      if (height > 0) chartHeight = Math.max(180, Math.round(height));
    });
    observer.observe(node);
    return () => observer.disconnect();
  });

  const leftMargin = $derived(activeMetric === 'cost' || activeMetric === 'latency' ? 72 : 56);
  const bounds = $derived({ width: chartWidth, height: chartHeight, left: leftMargin, right: 16, top: 12, bottom: 36 });
  const bucketLabel = $derived(granularity === 'day' ? formatDay : formatDate);
  const chart = $derived(buildMetricChart(seriesPoints, bounds, chartScale));

  const activeUsagePoint = $derived(
    !isTelemetryMetric && !isFeedbackMetric && activeIndex !== null && activeIndex >= 0 && activeIndex < points.length
      ? points[activeIndex]
      : null
  );
  const activeTelemetryPoint = $derived(
    isTelemetryMetric && activeIndex !== null && activeIndex >= 0 && activeIndex < telemetryPoints.length
      ? telemetryPoints[activeIndex]
      : null
  );
  const activeFeedbackPoint = $derived(
    isFeedbackMetric && activeIndex !== null && activeIndex >= 0 && activeIndex < feedbackPoints.length
      ? feedbackPoints[activeIndex]
      : null
  );
  const activeCoord = $derived(
    activeIndex !== null && activeIndex >= 0 && activeIndex < chart.coordinates.length
      ? chart.coordinates[activeIndex]
      : null
  );

  function formatTick(value: number): string {
    switch (activeMetric) {
      case 'cost':
        return formatCost(String(value), currency);
      case 'latency':
        return formatLatency(value);
      case 'error_rate':
        return formatPercent(value);
      case 'feedback':
        return formatFeedbackScore(value);
      default:
        return formatCompact(value);
    }
  }

  const scrubberValueText = $derived.by(() => {
    if (activeFeedbackPoint) {
      const when = bucketLabel(activeFeedbackPoint.bucket);
      if (activeFeedbackPoint.rated_request_count === 0 || activeFeedbackPoint.weighted_score == null) {
        return `${when}, no feedback recorded`;
      }
      return `${when}, weighted feedback ${formatFeedbackScore(activeFeedbackPoint.weighted_score)} across ${activeFeedbackPoint.rated_request_count} rated ${activeFeedbackPoint.rated_request_count === 1 ? 'request' : 'requests'} (${activeFeedbackPoint.feedback_count} ${activeFeedbackPoint.feedback_count === 1 ? 'entry' : 'entries'})`;
    }
    if (activeTelemetryPoint) {
      const when = bucketLabel(activeTelemetryPoint.bucket);
      if (activeMetric === 'requests') return `${when}, ${formatCompact(activeTelemetryPoint.request_count)} calls`;
      if (activeMetric === 'latency') {
        return `${when}, p95 latency ${formatLatency(activeTelemetryPoint.p95_latency_ms)}, p50 ${formatLatency(activeTelemetryPoint.p50_latency_ms)}`;
      }
      return `${when}, error rate ${activeTelemetryPoint.request_count > 0 ? formatPercent(activeTelemetryPoint.error_rate) : '—'} (${activeTelemetryPoint.error_count} of ${activeTelemetryPoint.request_count} ${toolCallPoints ? 'calls' : 'requests'})`;
    }
    if (activeUsagePoint) {
      const when = bucketLabel(activeUsagePoint.bucket);
      switch (activeMetric) {
        case 'cost':
          return `${when}, estimated cost ${formatCost(activeUsagePoint.estimated_cost, activeUsagePoint.currency)}`;
        case 'tokens':
          return `${when}, ${formatCompact(usagePointTokens(activeUsagePoint))} tokens`;
        default:
          return `${when}, ${formatCompact(activeUsagePoint.request_count)} requests`;
      }
    }
    return 'No bucket selected';
  });

  const showRetentionNotice = $derived(
    isTelemetryMetric && Boolean(telemetry?.data) && telemetry?.data?.coverage.range_complete === false
  );
  const showFeedbackRetentionNotice = $derived(
    isFeedbackMetric && Boolean(feedback?.data) && feedback?.data?.coverage.range_complete === false
  );

  function handleMetricSelect(value: string) {
    const next = value as UsageChartMetric;
    if (onMetricChange) {
      onMetricChange(next);
    } else {
      localMetric = next;
    }
  }

  function handlePointer(event: PointerEvent) {
    if (!chart.coordinates.length) return;
    const rect = (event.currentTarget as HTMLElement).getBoundingClientRect();
    if (rect.width <= 0) return;
    const targetX = ((event.clientX - rect.left) / rect.width) * bounds.width;
    activeIndex = nearestCoordinateIndex(chart.coordinates, targetX);
  }

  function handleKey(event: KeyboardEvent) {
    const step = stepBucketIndex(activeIndex, seriesPoints.length, event.key);
    if (!step.handled) return;
    if (event.key !== 'Escape') event.preventDefault();
    activeIndex = step.next;
  }

  function handleInteractivePointerEnter() {
    pointerInside = true;
  }

  function handleInteractivePointerLeave() {
    pointerInside = false;
    if (!chartInteractive?.contains(document.activeElement)) {
      activeIndex = null;
    }
  }

  function handleInteractiveFocusOut(event: FocusEvent) {
    const nextTarget = event.relatedTarget;
    if (nextTarget instanceof Node && chartInteractive?.contains(nextTarget)) return;
    if (pointerInside) return;
    activeIndex = null;
  }

  function handleInteractiveKeyDown(event: KeyboardEvent) {
    if (event.key !== 'Escape' || activeIndex === null) return;
    const returnFocusToScrubber =
      (document.activeElement !== chartScrubber && Boolean(chartInteractive?.contains(document.activeElement))) ||
      (event.target instanceof Node &&
        event.target !== chartScrubber &&
        Boolean(chartInteractive?.contains(event.target)));
    activeIndex = null;
    if (returnFocusToScrubber) {
      chartScrubber?.focus();
    }
  }
</script>

<figure class="card usage-chart" aria-labelledby="usage-chart-title">
  <figcaption class="chart-header">
    <h2 id="usage-chart-title">{chartTitle}</h2>
    <SegmentedRadioGroup
      label="Chart metric"
      name="usage-chart-metric"
      value={activeMetric}
      items={visibleMetricItems}
      hideLabel
      onChange={handleMetricSelect}
    />
  </figcaption>

  {#if showRetentionNotice && telemetry?.data}
    <div class="coverage-notice">
      <Callout tone="info">
        Telemetry covers the last {telemetry.data.coverage.retention_days} days of retained raw request history (since
        {formatDate(telemetry.data.coverage.retained_since)}). Earlier buckets in this range may be incomplete or empty;
        switch to Requests, Estimated cost, or Tokens for the full billing window.
      </Callout>
    </div>
  {:else if showFeedbackRetentionNotice && feedback?.data}
    <div class="coverage-notice">
      <Callout tone="info">
        Feedback covers the last {feedback.data.coverage.retention_days} days of retained raw request history (since
        {formatDate(feedback.data.coverage.retained_since)}). Earlier buckets in this range may be incomplete or empty.
      </Callout>
    </div>
  {/if}

  {#if isTelemetryMetric && telemetry?.isPending}
    <div class="chart-empty">
      <Skeleton label="Loading latency and error telemetry…" />
    </div>
  {:else if isTelemetryMetric && telemetry?.isError}
    <div class="chart-empty">
      <Callout tone="danger">
        {errorMessage(telemetry.error, 'Telemetry could not be loaded.')}
        {#snippet actions()}
          <Button small onclick={() => telemetry.refetch()} srContext="telemetry chart">Try again</Button>
        {/snippet}
      </Callout>
    </div>
  {:else if isFeedbackMetric && feedback?.isPending}
    <div class="chart-empty">
      <Skeleton label="Loading weighted feedback trends…" />
    </div>
  {:else if isFeedbackMetric && feedback?.isError}
    <div class="chart-empty">
      <Callout tone="danger">
        {errorMessage(feedback.error, 'Feedback trends could not be loaded.')}
        {#snippet actions()}
          <Button small onclick={() => feedback.refetch()} srContext="feedback chart">Try again</Button>
        {/snippet}
      </Callout>
    </div>
  {:else if seriesPoints.length === 0}
    <div class="chart-empty">
      <EmptyState
        title={isFeedbackMetric
          ? 'No feedback recorded'
          : isTelemetryMetric
            ? 'No telemetry recorded'
            : 'No usage recorded'}
      >
        {#if isFeedbackMetric}
          Adjust the time range or filters, or submit request feedback to track quality over time.
        {:else if isTelemetryMetric}
          Adjust the time range or filters to inspect latency and error-rate trends.
        {:else}
          Adjust the time range or filters to inspect request volume and spend.
        {/if}
      </EmptyState>
    </div>
  {:else}
    <!-- svelte-ignore a11y_no_static_element_interactions (Wraps the focusable scrubber and readout link to coordinate shared hover, focusout, and Escape dismissal.) -->
    <div
      bind:this={chartInteractive}
      class="chart-interactive"
      onpointerenter={handleInteractivePointerEnter}
      onpointerleave={handleInteractivePointerLeave}
      onfocusout={handleInteractiveFocusOut}
      onkeydown={handleInteractiveKeyDown}
    >
      <!-- svelte-ignore a11y_no_static_element_interactions (The range input inside the chart owns keyboard bucket selection.) -->
      <div bind:this={chartContainer} class="chart" onpointerdown={handlePointer} onpointermove={handlePointer}>
        <input
          bind:this={chartScrubber}
          class="chart-scrubber"
          type="range"
          min="0"
          max={Math.max(0, seriesPoints.length - 1)}
          value={activeIndex ?? 0}
          aria-label="Inspect usage bucket"
          aria-valuetext={scrubberValueText}
          oninput={(event) => (activeIndex = Number(event.currentTarget.value))}
          onkeydown={handleKey}
        />
        <svg viewBox={`0 0 ${bounds.width} ${bounds.height}`} aria-hidden="true">
          {#each chart.ticks as tick (tick.y)}
            <line class="grid" x1={bounds.left} x2={bounds.width - bounds.right} y1={tick.y} y2={tick.y} />
            <text class="axis-label" x={bounds.left - 8} y={tick.y + 4} text-anchor="end">
              {formatTick(tick.value)}
            </text>
          {/each}
          {#if chart.zeroY !== null}
            <line
              class="zero-line"
              x1={bounds.left}
              x2={bounds.width - bounds.right}
              y1={chart.zeroY}
              y2={chart.zeroY}
            />
          {/if}
          {#if activeCoord}
            <line
              class="crosshair"
              x1={activeCoord.x}
              x2={activeCoord.x}
              y1={bounds.top}
              y2={bounds.height - bounds.bottom}
            />
          {/if}
          {#each chart.segments as segment, segIndex (segIndex)}
            {#if segment.area}
              <polygon class="area" points={segment.area} />
            {/if}
            {#if segment.polyline}
              <polyline class="series" points={segment.polyline} />
            {/if}
          {/each}
          {#each chart.coordinates as point, index (seriesPoints[index].bucket)}
            {#if point.y !== null}
              <circle
                class="point"
                class:active={index === activeIndex}
                cx={point.x}
                cy={point.y}
                r={index === activeIndex ? 4.5 : 2.5}
              />
            {/if}
          {/each}
          <text class="axis-label" x={bounds.left} y={bounds.height - 8}>
            {bucketLabel(seriesPoints[0].bucket)}
          </text>
          {#if seriesPoints.length > 1}
            <text class="axis-label" x={bounds.width - bounds.right} y={bounds.height - 8} text-anchor="end">
              {bucketLabel(seriesPoints.at(-1)?.bucket)}
            </text>
          {/if}
        </svg>
      </div>
      <div class="readout" aria-live="polite">
        {#if activeFeedbackPoint}
          <span class="readout-time">{bucketLabel(activeFeedbackPoint.bucket)}</span>
          {#if activeFeedbackPoint.rated_request_count > 0 && activeFeedbackPoint.weighted_score != null}
            <span>score {formatFeedbackScore(activeFeedbackPoint.weighted_score)}</span>
            <span>{formatCompact(activeFeedbackPoint.rated_request_count)} rated req</span>
            <span>{formatCompact(activeFeedbackPoint.feedback_count)} feedback entries</span>
          {:else}
            <span class="muted">No feedback in this bucket</span>
          {/if}
          {#if applied && canViewRequests && activeFeedbackPoint.rated_request_count > 0}
            <a
              class="readout-link"
              href={usageBucketRequestsHref(activeFeedbackPoint.bucket, granularity, applied, { ratedOnly: true })}
            >
              View rated requests
            </a>
          {/if}
        {:else if activeTelemetryPoint}
          <span class="readout-time">{bucketLabel(activeTelemetryPoint.bucket)}</span>
          <span>p95 {formatLatency(activeTelemetryPoint.p95_latency_ms)}</span>
          <span>p50 {formatLatency(activeTelemetryPoint.p50_latency_ms)}</span>
          <span>mean {formatLatency(activeTelemetryPoint.mean_latency_ms)}</span>
          {#if toolCallPoints}<span>{formatCompact(activeTelemetryPoint.request_count)} calls</span>{:else}<span>
              TTFT {formatLatency(activeTelemetryPoint.p95_ttft_ms)}
            </span>{/if}
          <span>
            {activeTelemetryPoint.request_count > 0 ? formatPercent(activeTelemetryPoint.error_rate) : '—'} errors ({formatCompact(
              activeTelemetryPoint.error_count
            )} / {formatCompact(activeTelemetryPoint.request_count)})
          </span>
          {#if applied && canViewRequests}
            <a
              class="readout-link"
              href={usageBucketRequestsHref(activeTelemetryPoint.bucket, granularity, applied, {
                errorsOnly: activeMetric === 'error_rate'
              })}
            >
              {activeMetric === 'error_rate' ? 'View errors' : 'View requests'}
            </a>
          {/if}
        {:else if activeUsagePoint}
          <span class="readout-time">{bucketLabel(activeUsagePoint.bucket)}</span>
          <span>{formatCompact(activeUsagePoint.request_count)} req</span>
          <span>
            {formatCompact(usagePointTokens(activeUsagePoint))} tokens ({formatCompact(activeUsagePoint.input_tokens)} in
            /
            {formatCompact(activeUsagePoint.output_tokens)} out)
          </span>
          <span>
            {formatCost(activeUsagePoint.estimated_cost, activeUsagePoint.currency)}
          </span>
          {#if applied && canViewRequests}
            <a class="readout-link" href={usageBucketRequestsHref(activeUsagePoint.bucket, granularity, applied)}>
              View requests
            </a>
          {/if}
        {:else}
          <span class="muted">Hover or focus chart to inspect buckets</span>
        {/if}
      </div>
    </div>
    <UsageChartTable
      {points}
      {telemetryPoints}
      toolCalls={Boolean(toolCallPoints)}
      {feedbackPoints}
      metric={activeMetric}
      {granularity}
      {applied}
      {canViewRequests}
      {bucketLabel}
    />
  {/if}
</figure>

<style>
  .usage-chart {
    margin: 1rem 0 0;
    padding: var(--pad-card);
  }
  .chart-header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem 1rem;
  }
  .chart-header h2 {
    margin: 0;
  }
  .coverage-notice {
    margin-top: 0.75rem;
  }
  .chart-empty {
    margin-top: 1rem;
  }
  .chart-interactive {
    display: flex;
    flex-direction: column;
    gap: 0.35rem;
    margin-top: 1rem;
  }
  .readout {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.4rem 1rem;
    min-height: 1.5rem;
    color: var(--foreground-subtle);
    font-size: var(--text-caption);
    font-variant-numeric: tabular-nums;
  }
  .readout-time {
    color: var(--foreground);
  }
  .readout-link {
    color: var(--foreground-muted);
    font-weight: 500;
    text-decoration: underline;
    text-decoration-color: var(--border-strong);
    text-underline-offset: 3px;
  }
  @media (hover: hover) {
    .readout-link:hover {
      color: var(--foreground);
      text-decoration-color: currentColor;
    }
  }
  .chart {
    position: relative;
    width: 100%;
    height: 18rem;
    border-radius: var(--radius-item);
    cursor: crosshair;
  }
  .chart:has(:focus-visible) {
    outline: 2px solid var(--focus);
    outline-offset: 2px;
  }
  .chart-scrubber {
    position: absolute;
    z-index: 1;
    inset: 0;
    width: 100%;
    height: 100%;
    margin: 0;
    opacity: 0;
    pointer-events: none;
  }
  svg {
    width: 100%;
    height: 100%;
    overflow: visible;
  }
  .grid {
    stroke: var(--border-hairline);
    stroke-width: 1;
  }
  .zero-line {
    stroke: var(--border-strong);
    stroke-width: 1.25;
    stroke-dasharray: 4 3;
  }
  .crosshair {
    stroke: var(--border-strong);
    stroke-width: 1;
  }
  .area {
    fill: var(--chart);
    fill-opacity: 0.08;
  }
  .series {
    fill: none;
    stroke: var(--chart);
    stroke-width: 1.5;
    stroke-linejoin: round;
    stroke-linecap: round;
  }
  .point {
    fill: var(--surface);
    stroke: var(--chart);
    stroke-width: 1.5;
  }
  .point.active {
    fill: var(--chart);
    stroke: var(--foreground);
  }
  .axis-label {
    fill: var(--foreground-subtle);
    font-size: var(--text-caption);
    font-variant-numeric: tabular-nums;
  }
  @media (max-width: 40rem) {
    .usage-chart {
      padding: 1rem;
    }
    .chart {
      height: 15rem;
    }
  }
  @media (forced-colors: active) {
    .area {
      display: none;
    }
  }
</style>
