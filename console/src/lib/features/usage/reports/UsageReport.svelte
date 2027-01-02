<script lang="ts">
  import { SvelteSet } from 'svelte/reactivity';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { createQuery, type CreateQueryResult } from '@tanstack/svelte-query';
  import EntityLink from '#lib/components/EntityLink.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusAnnouncer from '#lib/components/StatusAnnouncer.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { errorMessage } from '#lib/management/http.js';
  import { apiKeyQueries } from '#lib/domain/api-keys/api.js';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { providerQueries } from '#lib/domain/providers/api.js';
  import { routeQueries } from '#lib/domain/routes/api.js';
  import ResponseCacheSummary from './ResponseCacheSummary.svelte';
  import UsageChart from './UsageChart.svelte';
  import UnpricedBreakdown from './UnpricedBreakdown.svelte';
  import { presentEstimate } from './estimatePresentation.js';
  import { feedbackBucketTone, feedbackScoreTone, formatFeedbackScore } from './feedbackPresentation.js';
  import {
    hasRequestDrilldown,
    isUsageDimensionSentinel,
    usageFeedbackRequestsHref,
    usageRowRequestsHref
  } from './usageLinks.js';
  import { formatCompact, formatCost, formatLatency, formatOutputTps, formatPercent } from '#lib/format.js';
  import type {
    UsageFeedback,
    UsageFeedbackBreakdown,
    UsagePoint,
    UsageSummary,
    UsageTelemetry,
    UsageTelemetryBreakdown
  } from '#lib/domain/usage/api.js';
  import type { CacheStatistics, usageBreakdown } from '#lib/features/usage/usage.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    dimensionLabels,
    effectiveAttributionBreakdownKey,
    type UsageChartMetric,
    type UsageState
  } from './usageState.js';

  type Report = {
    summary: UsageSummary;
    points: UsagePoint[];
    breakdown: Awaited<ReturnType<typeof usageBreakdown>>['items'];
  };

  let {
    report,
    applied,
    cacheStats,
    telemetry,
    telemetryBreakdown,
    feedback,
    feedbackBreakdown,
    onMetricChange
  }: {
    report: Pick<Report, 'summary' | 'points' | 'breakdown'>;
    applied: UsageState;
    cacheStats?: CreateQueryResult<CacheStatistics>;
    telemetry?: CreateQueryResult<UsageTelemetry>;
    telemetryBreakdown?: CreateQueryResult<UsageTelemetryBreakdown>;
    feedback?: CreateQueryResult<UsageFeedback>;
    feedbackBreakdown?: CreateQueryResult<UsageFeedbackBreakdown>;
    onMetricChange?: (metric: UsageChartMetric) => void;
  } = $props();

  const role = useRole();
  const canViewRequests = $derived(role.allows('GET /api/v1/requests'));

  const routes = createQuery(() => ({
    ...routeQueries.all(),
    enabled: applied.dimension === 'route' && role.allows('GET /api/v1/routes')
  }));
  const providers = createQuery(() => ({
    ...providerQueries.all(),
    enabled: applied.dimension === 'provider' && role.allows('GET /api/v1/providers')
  }));
  const apiKeys = createQuery(() => ({
    ...apiKeyQueries.all(),
    enabled: applied.dimension === 'api_key' && role.allows('GET /api/v1/api-keys')
  }));
  const projects = createQuery(() => ({
    ...projectQueries.memberships(),
    enabled: applied.dimension === 'project' && role.allows('GET /api/v1/project-memberships')
  }));

  const routeBySlug = $derived(new Map((routes.data ?? []).map((route) => [route.slug, route])));
  const routeById = $derived(new Map((routes.data ?? []).map((route) => [route.id, route])));
  const providerById = $derived(new Map((providers.data ?? []).map((provider) => [provider.id, provider])));
  const apiKeyById = $derived(new Map((apiKeys.data ?? []).map((key) => [key.id, key])));
  const projectById = $derived(new Map((projects.data ?? []).map((project) => [project.id, project])));

  function dimensionTarget(value: string) {
    if (isUsageDimensionSentinel(applied.dimension, value)) {
      return { kind: null, id: null, label: value, copyValue: null, copyAriaLabel: undefined };
    }
    switch (applied.dimension) {
      case 'route': {
        const route = routeBySlug.get(value) ?? routeById.get(value);
        if (route) {
          return {
            kind: 'route' as const,
            id: route.id,
            label: route.slug,
            copyValue: route.id,
            copyAriaLabel: `Copy route ID ${route.id}`
          };
        }
        return { kind: null, id: null, label: value, copyValue: value, copyAriaLabel: `Copy route ${value}` };
      }
      case 'provider': {
        const provider = providerById.get(value);
        return {
          kind: provider ? ('provider' as const) : null,
          id: provider ? provider.id : null,
          label: provider ? provider.name : value,
          copyValue: value,
          copyAriaLabel: `Copy provider ID ${value}`
        };
      }
      case 'api_key': {
        const key = apiKeyById.get(value);
        return {
          kind: key ? ('api_key' as const) : null,
          id: key ? key.id : null,
          label: key ? key.name : value,
          copyValue: value,
          copyAriaLabel: `Copy API key ID ${value}`
        };
      }
      case 'project': {
        const project = projectById.get(value);
        return {
          kind: project ? ('project' as const) : null,
          id: project ? project.id : null,
          label: project ? project.name : value,
          copyValue: value,
          copyAriaLabel: `Copy project ID ${value}`
        };
      }
      case 'session':
        return {
          kind: 'session' as const,
          id: value,
          label: value,
          copyValue: value,
          copyAriaLabel: `Copy session ID ${value}`
        };
      default:
        return { kind: null, id: null, label: value, copyValue: null, copyAriaLabel: undefined };
    }
  }

  const estimate = $derived(presentEstimate(report.summary));
  const dimensionLabel = $derived(dimensionLabels[applied.dimension]);
  const hasFilters = $derived(
    Object.entries(applied.filters).some(([key, value]) => key !== 'start' && key !== 'end' && Boolean(value))
  );
  const showTelemetryColumns = $derived(Boolean(telemetryBreakdown));
  const telemetryBreakdownPending = $derived(Boolean(telemetryBreakdown?.isPending && !telemetryBreakdown.data));
  const telemetryBreakdownError = $derived(Boolean(telemetryBreakdown?.isError));
  const telemetryBreakdownUnavailable = $derived(Boolean(telemetryBreakdown?.isError && !telemetryBreakdown.data));
  const telemetryByDimension = $derived(
    new Map((telemetryBreakdown?.data?.items ?? []).map((item) => [item.dimension, item]))
  );
  const telemetryCoverage = $derived(telemetryBreakdown?.data?.coverage ?? telemetry?.data?.coverage);
  const showFeedbackColumns = $derived(Boolean(feedbackBreakdown));
  const feedbackBreakdownPending = $derived(Boolean(feedbackBreakdown?.isPending && !feedbackBreakdown.data));
  const feedbackBreakdownError = $derived(Boolean(feedbackBreakdown?.isError));
  const feedbackBreakdownUnavailable = $derived(Boolean(feedbackBreakdown?.isError && !feedbackBreakdown.data));
  const feedbackByDimension = $derived(
    new Map((feedbackBreakdown?.data?.items ?? []).map((item) => [item.dimension, item]))
  );
  const feedbackCoverage = $derived(feedbackBreakdown?.data?.coverage ?? feedback?.data?.coverage);
  const feedbackDistributionMax = $derived(
    Math.max(1, ...(feedback?.data?.distribution.buckets.map((bucket) => bucket.count) ?? [0]))
  );
  const showRequestLinks = $derived(canViewRequests && hasRequestDrilldown(applied.dimension));
  const breakdownColspan = $derived(
    6 + (showTelemetryColumns ? 3 : 0) + (showFeedbackColumns ? 2 : 0) + (showRequestLinks ? 1 : 0)
  );

  function hasNonZeroValue(value: string | null | undefined): boolean {
    if (value == null || value.trim() === '') return false;
    const parsed = Number(value);
    return Number.isFinite(parsed) && parsed !== 0;
  }

  const activeSpecialtyCount = $derived.by(() => {
    const summary = report.summary;
    const hasAudioOrImage =
      hasNonZeroValue(summary.audio_input_tokens) ||
      hasNonZeroValue(summary.audio_output_tokens) ||
      hasNonZeroValue(summary.image_input_tokens) ||
      hasNonZeroValue(summary.image_output_tokens);
    const hasMediaUnits = hasNonZeroValue(summary.media_units);
    const hasAllocatedCommitment = hasNonZeroValue(summary.allocated_commitment);
    return Number(hasAudioOrImage) + Number(hasMediaUnits) + Number(hasAllocatedCommitment);
  });

  const expandedRows = new SvelteSet<string>();

  function rowExpansionKey(dimension: string): string {
    return `${applied.dimension}:${dimension}`;
  }

  function isRowExpanded(dimension: string): boolean {
    return expandedRows.has(rowExpansionKey(dimension));
  }

  function toggleRow(dimension: string) {
    const key = rowExpansionKey(dimension);
    if (expandedRows.has(key)) {
      expandedRows.delete(key);
    } else {
      expandedRows.add(key);
    }
  }
</script>

<section class="metric-grid usage-metrics" aria-label="Usage summary">
  <article class="card metric-card">
    <p>Charge</p>
    <strong class:unpriced={report.summary.charge == null}>
      {formatCost(report.summary.charge, report.summary.currency)}
    </strong>
    {#if report.summary.uncharged_attempt_count > 0}<StatusBadge
        tone="warning"
        label={`${report.summary.uncharged_attempt_count} uncharged`}
      />{/if}
  </article>
  <article class="card metric-card">
    <p>Estimated cost</p>
    <strong class:unpriced={report.summary.estimated_cost == null}>
      {formatCost(report.summary.estimated_cost, report.summary.currency)}
    </strong>
  </article>
  <article class="card metric-card">
    <p>Requests</p>
    <strong>{formatCompact(report.summary.request_count)}</strong>
  </article>
  <article class="card metric-card">
    <p>Input / output tokens</p>
    <strong>
      {formatCompact(report.summary.input_tokens)} / {formatCompact(report.summary.output_tokens)}
    </strong>
  </article>
</section>

{#if telemetry}
  {@const telemetrySummary = telemetry.data?.summary}
  <section class="telemetry-summary-section" aria-label="Latency and reliability summary">
    {#if telemetry.isPending && !telemetrySummary}
      <div class="card telemetry-state">
        <Skeleton label="Loading latency and reliability summary…" rows={3} />
      </div>
    {:else}
      {#if telemetry.isError}
        <div class="telemetry-callout">
          <Callout tone="danger">
            {#if telemetrySummary}
              Latency and reliability summary could not be refreshed. {errorMessage(
                telemetry.error,
                'Showing previous values.'
              )}
            {:else}
              {errorMessage(telemetry.error, 'Latency and reliability summary could not be loaded.')}
            {/if}
            {#snippet actions()}
              <Button
                small
                busy={Boolean(telemetry.isFetching)}
                onclick={() => telemetry.refetch()}
                srContext="latency and reliability summary"
              >
                Try again
              </Button>
            {/snippet}
          </Callout>
        </div>
      {/if}
      {#if telemetrySummary || !telemetry.isError}
        <div class="metric-grid usage-metrics telemetry-metrics">
          <article class="card metric-card">
            <p>p95 latency</p>
            <strong>{telemetrySummary ? formatLatency(telemetrySummary.p95_latency_ms) : '—'}</strong>
            {#if telemetrySummary}
              <small>
                p50 {formatLatency(telemetrySummary.p50_latency_ms)} · mean {formatLatency(
                  telemetrySummary.mean_latency_ms
                )}
              </small>
            {/if}
          </article>
          <article class="card metric-card">
            <p>p95 TTFT</p>
            <strong>{telemetrySummary ? formatLatency(telemetrySummary.p95_ttft_ms) : '—'}</strong>
            {#if telemetrySummary}
              <small>Time to first token across retained requests</small>
            {/if}
          </article>
          <article class="card metric-card">
            <p>Error rate</p>
            <strong>
              {telemetrySummary && telemetrySummary.request_count > 0
                ? formatPercent(telemetrySummary.error_rate)
                : '—'}
            </strong>
            {#if telemetrySummary}
              <small>
                {formatCompact(telemetrySummary.error_count)} errors of {formatCompact(telemetrySummary.request_count)}
                requests
              </small>
            {/if}
          </article>
        </div>
      {/if}
    {/if}
  </section>
{/if}

{#if feedback}
  {@const feedbackSummary = feedback.data?.summary}
  {@const feedbackDistribution = feedback.data?.distribution}
  {@const summaryCoverage = feedback.data?.coverage}
  <section class="feedback-summary-section" aria-label="Feedback summary">
    {#if feedback.isPending && !feedbackSummary}
      <div class="card telemetry-state">
        <Skeleton label="Loading feedback summary…" rows={3} />
      </div>
    {:else}
      {#if feedback.isError}
        <div class="telemetry-callout">
          <Callout tone="danger">
            {#if feedbackSummary}
              Feedback summary could not be refreshed. {errorMessage(feedback.error, 'Showing previous values.')}
            {:else}
              {errorMessage(feedback.error, 'Feedback summary could not be loaded.')}
            {/if}
            {#snippet actions()}
              <Button
                small
                busy={Boolean(feedback.isFetching)}
                onclick={() => feedback.refetch()}
                srContext="feedback summary"
              >
                Try again
              </Button>
            {/snippet}
          </Callout>
        </div>
      {/if}
      {#if feedbackSummary || !feedback.isError}
        <div class="metric-grid usage-metrics feedback-metrics">
          <article class="card metric-card">
            <div class="metric-card-header">
              <p>Weighted feedback</p>
              {#if summaryCoverage && !summaryCoverage.range_complete}
                <StatusBadge tone="warning" label={`Last ${summaryCoverage.retention_days} days`} />
              {/if}
            </div>
            <div class="feedback-score-row">
              <strong>
                {feedbackSummary && feedbackSummary.rated_request_count > 0
                  ? formatFeedbackScore(feedbackSummary.weighted_score)
                  : '—'}
              </strong>
              {#if feedbackSummary && feedbackSummary.rated_request_count > 0 && feedbackSummary.weighted_score != null}
                <StatusBadge
                  tone={feedbackScoreTone(feedbackSummary.weighted_score)}
                  label={feedbackSummary.weighted_score > 0
                    ? 'Positive'
                    : feedbackSummary.weighted_score < 0
                      ? 'Negative'
                      : 'Neutral'}
                />
              {/if}
            </div>
            {#if feedbackSummary}
              <small>
                {#if feedbackSummary.rated_request_count > 0}
                  {formatCompact(feedbackSummary.rated_request_count)} rated
                  {feedbackSummary.rated_request_count === 1 ? 'request' : 'requests'} ·
                  {formatCompact(feedbackSummary.feedback_count)}
                  {feedbackSummary.feedback_count === 1 ? 'entry' : 'entries'}
                {:else}
                  No feedback recorded in this window
                {/if}
              </small>
            {/if}
            {#if canViewRequests && feedbackSummary && feedbackSummary.rated_request_count > 0}
              <div class="feedback-card-action">
                <a class="requests-link" href={usageFeedbackRequestsHref(applied)}>View rated requests</a>
              </div>
            {/if}
          </article>
          <article class="card metric-card feedback-distribution-card">
            <div class="metric-card-header">
              <p>Score distribution (-10 to +10)</p>
              {#if feedbackDistribution}
                <span class="distribution-polarity">
                  {formatCompact(feedbackDistribution.negative_count)} neg ·
                  {formatCompact(feedbackDistribution.neutral_count)} neutral ·
                  {formatCompact(feedbackDistribution.positive_count)} pos
                </span>
              {/if}
            </div>
            {#if feedbackDistribution}
              <ul class="distribution-list">
                {#each feedbackDistribution.buckets as bucket (bucket.label)}
                  {@const tone = feedbackBucketTone(bucket.min, bucket.max)}
                  {@const pct =
                    bucket.count > 0 ? Math.max(4, Math.round((bucket.count / feedbackDistributionMax) * 100)) : 0}
                  <li class="distribution-row">
                    <span class="distribution-label">{bucket.label}</span>
                    <span class="distribution-track" aria-hidden="true">
                      <span class={['distribution-bar', `distribution-bar-${tone}`]} style={`width: ${pct}%`}></span>
                    </span>
                    <span class="distribution-count">{formatCompact(bucket.count)}</span>
                  </li>
                {/each}
              </ul>
            {:else}
              <small>No score distribution available</small>
            {/if}
          </article>
        </div>
      {/if}
    {/if}
  </section>
{/if}

<div class="secondary-disclosure">
  <Advanced label="Additional metrics and diagnostics">
    {#snippet badge()}
      {#if activeSpecialtyCount > 0}
        <StatusBadge label={`${activeSpecialtyCount} active`} />
      {/if}
    {/snippet}
    <section class="metric-grid usage-metrics secondary-metrics" aria-label="Additional metrics and diagnostics">
      <article class="card metric-card">
        <p>Cached input tokens</p>
        <strong>{formatCompact(report.summary.cached_input_tokens)}</strong>
      </article>
      <article class="card metric-card">
        <p>Cache write tokens</p>
        <strong>{formatCompact(report.summary.cache_write_input_tokens)}</strong>
        <small>
          5m {formatCompact(report.summary.cache_write_5m_input_tokens)} · 1h {formatCompact(
            report.summary.cache_write_1h_input_tokens
          )}
        </small>
      </article>
      <article class="card metric-card">
        <p>Audio / image tokens</p>
        <strong>
          {formatCompact(report.summary.audio_input_tokens)} · {formatCompact(report.summary.image_input_tokens)}
        </strong>
        <small>
          Audio and image input. Output {formatCompact(report.summary.audio_output_tokens)} · {formatCompact(
            report.summary.image_output_tokens
          )}
        </small>
      </article>
      <article class="card metric-card">
        <p>Media units</p>
        <strong>{formatCompact(report.summary.media_units)}</strong>
      </article>
      <article class="card metric-card">
        <p>Allocated commitment</p>
        <strong>
          {formatCost(report.summary.allocated_commitment, report.summary.currency)}
        </strong>
      </article>
      <article class="card metric-card">
        <p>Input estimate error</p>
        <strong>{estimate.error}</strong>
        <small>
          {estimate.note}{#if estimate.hasSample}
            {estimate.comparison} estimated / reported input across {estimate.sample}
            that had both.{/if}
        </small>
      </article>
    </section>
  </Advanced>
</div>

{#if cacheStats}
  <ResponseCacheSummary query={cacheStats} {applied} />
{/if}

<UsageChart
  points={report.points}
  {telemetry}
  {feedback}
  metric={applied.metric ?? 'requests'}
  granularity={applied.granularity}
  {applied}
  {onMetricChange}
/>

<UnpricedBreakdown filters={applied.filters} />

<section class="section" aria-labelledby="breakdown-title">
  <div class="section-heading">
    <h2 id="breakdown-title">
      {dimensionLabel} breakdown{applied.dimension === 'attribution'
        ? ` (${effectiveAttributionBreakdownKey(applied.filters)})`
        : ''}
    </h2>
    <div class="breakdown-badges">
      <StatusBadge label={`Top ${report.breakdown.length}`} />
      <StatusAnnouncer
        message={telemetryBreakdownPending && feedbackBreakdownPending
          ? 'Loading telemetry and feedback…'
          : telemetryBreakdownPending
            ? 'Loading telemetry…'
            : feedbackBreakdownPending
              ? 'Loading feedback…'
              : ''}
      />
      {#if telemetryBreakdownPending}
        <span aria-hidden="true"><StatusBadge label="Loading telemetry…" /></span>
      {/if}
      {#if feedbackBreakdownPending}
        <span aria-hidden="true"><StatusBadge label="Loading feedback…" /></span>
      {/if}
      {#if showTelemetryColumns && telemetryCoverage && !telemetryCoverage.range_complete}
        <StatusBadge tone="warning" label={`Telemetry: last ${telemetryCoverage.retention_days} days`} />
      {/if}
      {#if showFeedbackColumns && feedbackCoverage && !feedbackCoverage.range_complete}
        <StatusBadge tone="warning" label={`Feedback: last ${feedbackCoverage.retention_days} days`} />
      {/if}
    </div>
  </div>
  {#if showTelemetryColumns && telemetryBreakdownError}
    <div class="breakdown-callout">
      <Callout tone="danger">
        {#if telemetryBreakdown?.data}
          Per-{dimensionLabel.toLowerCase()} telemetry could not be refreshed. {errorMessage(
            telemetryBreakdown.error,
            'Showing previous values.'
          )}
        {:else}
          {errorMessage(
            telemetryBreakdown?.error,
            `Per-${dimensionLabel.toLowerCase()} telemetry could not be loaded.`
          )}
        {/if}
        {#snippet actions()}
          <Button
            small
            busy={Boolean(telemetryBreakdown?.isFetching)}
            onclick={() => telemetryBreakdown?.refetch()}
            srContext="telemetry breakdown"
          >
            Try again
          </Button>
        {/snippet}
      </Callout>
    </div>
  {/if}
  {#if showFeedbackColumns && feedbackBreakdownError}
    <div class="breakdown-callout">
      <Callout tone="danger">
        {#if feedbackBreakdown?.data}
          Per-{dimensionLabel.toLowerCase()} feedback could not be refreshed. {errorMessage(
            feedbackBreakdown.error,
            'Showing previous values.'
          )}
        {:else}
          {errorMessage(feedbackBreakdown?.error, `Per-${dimensionLabel.toLowerCase()} feedback could not be loaded.`)}
        {/if}
        {#snippet actions()}
          <Button
            small
            busy={Boolean(feedbackBreakdown?.isFetching)}
            onclick={() => feedbackBreakdown?.refetch()}
            srContext="feedback breakdown"
          >
            Try again
          </Button>
        {/snippet}
      </Callout>
    </div>
  {/if}
  <QueryTable
    emptyText="Choose a wider time range or remove filters."
    rows={report.breakdown}
    key={(item) => item.dimension}
    emptyTitle="No usage in this time range"
    filtering={hasFilters}
    itemLabel={['breakdown row', 'breakdown rows']}
    label="Usage breakdown"
    caption={`Usage breakdown by ${dimensionLabel}`}
    columns={[
      dimensionLabel,
      { label: 'Requests', num: true },
      { label: 'Input / output tokens', num: true },
      { label: 'Estimated cost', num: true },
      { label: 'Charge', num: true },
      ...(showTelemetryColumns
        ? [
            { label: 'p95 latency', num: true },
            { label: 'Error rate', num: true },
            { label: 'Output TPS', num: true }
          ]
        : []),
      ...(showFeedbackColumns
        ? [
            { label: 'Feedback score', num: true },
            { label: 'Rated requests', num: true }
          ]
        : []),
      'Completeness',
      ...(showRequestLinks ? [{ label: 'Actions', num: true }] : [])
    ]}
  >
    {#snippet row(item, index)}
      {@const expanded = isRowExpanded(item.dimension)}
      {@const detailId = `usage-breakdown-detail-${index}`}
      {@const target = dimensionTarget(item.dimension)}
      {@const rowTelemetry = showTelemetryColumns ? telemetryByDimension.get(item.dimension) : undefined}
      {@const rowFeedback = showFeedbackColumns ? feedbackByDimension.get(item.dimension) : undefined}
      <td class="dimension-cell">
        <div class="dimension-cell-content">
          <Button
            variant="quiet"
            small
            icon
            class="row-expand-toggle"
            aria-expanded={expanded}
            aria-controls={expanded ? detailId : undefined}
            aria-label={`${expanded ? 'Hide' : 'Show'} details for ${item.dimension}`}
            onclick={() => toggleRow(item.dimension)}
          >
            <span class={['row-expand-icon', expanded && 'expanded']}>
              <NavIcon name="chevron" size={16} />
            </span>
          </Button>
          <EntityLink
            kind={target.kind}
            id={target.id}
            label={target.label}
            strong
            truncate
            copy={Boolean(target.copyValue)}
            copyValue={target.copyValue}
            copyAriaLabel={target.copyAriaLabel}
          />
        </div>
      </td>
      <td class="num">{formatCompact(item.request_count)}</td>
      <td class="num">
        {formatCompact(item.input_tokens)} / {formatCompact(item.output_tokens)}
      </td>
      <td class="num">
        {formatCost(item.estimated_cost, item.currency)}
      </td>
      <td class="num">
        {formatCost(item.charge, item.currency)}{#if item.uncharged_attempt_count > 0}
          <StatusBadge tone="warning" label={`${item.uncharged_attempt_count} uncharged`} />
        {/if}
      </td>
      {#if showTelemetryColumns}
        <td class="num">
          {#if telemetryBreakdownPending}
            <div class="telemetry-skeleton"><Skeleton inline silent label="Loading p95 latency…" /></div>
          {:else if telemetryBreakdownUnavailable}
            <span class="muted">Unavailable</span>
          {:else}
            {rowTelemetry ? formatLatency(rowTelemetry.p95_latency_ms) : '—'}
          {/if}
        </td>
        <td class="num">
          {#if telemetryBreakdownPending}
            <div class="telemetry-skeleton"><Skeleton inline silent label="Loading error rate…" /></div>
          {:else if telemetryBreakdownUnavailable}
            <span class="muted">Unavailable</span>
          {:else}
            {rowTelemetry && rowTelemetry.request_count > 0 ? formatPercent(rowTelemetry.error_rate) : '—'}
          {/if}
        </td>
        <td class="num">
          {#if telemetryBreakdownPending}
            <div class="telemetry-skeleton"><Skeleton inline silent label="Loading output TPS…" /></div>
          {:else if telemetryBreakdownUnavailable}
            <span class="muted">Unavailable</span>
          {:else}
            {rowTelemetry ? formatOutputTps(rowTelemetry.mean_output_tps) : '—'}
          {/if}
        </td>
      {/if}
      {#if showFeedbackColumns}
        <td class="num">
          {#if feedbackBreakdownPending}
            <div class="telemetry-skeleton"><Skeleton inline silent label="Loading feedback score…" /></div>
          {:else if feedbackBreakdownUnavailable}
            <span class="muted">Unavailable</span>
          {:else if rowFeedback && rowFeedback.rated_request_count > 0 && rowFeedback.weighted_score != null}
            <StatusBadge
              tone={feedbackScoreTone(rowFeedback.weighted_score)}
              label={formatFeedbackScore(rowFeedback.weighted_score)}
              srLabel={`Weighted feedback score ${formatFeedbackScore(rowFeedback.weighted_score)}`}
            />
          {:else}
            —
          {/if}
        </td>
        <td class="num">
          {#if feedbackBreakdownPending}
            <div class="telemetry-skeleton"><Skeleton inline silent label="Loading rated requests…" /></div>
          {:else if feedbackBreakdownUnavailable}
            <span class="muted">Unavailable</span>
          {:else if rowFeedback && rowFeedback.rated_request_count > 0}
            {@const ratedHref = canViewRequests
              ? usageRowRequestsHref(applied.dimension, item.dimension, applied, { ratedOnly: true })
              : null}
            {#if ratedHref}
              <a class="requests-link" href={ratedHref} aria-label={`View rated requests for ${item.dimension}`}>
                {formatCompact(rowFeedback.rated_request_count)}
              </a>
            {:else}
              {formatCompact(rowFeedback.rated_request_count)}
            {/if}
          {:else}
            —
          {/if}
        </td>
      {/if}
      <td>
        {#if item.incomplete_count > 0}
          <StatusBadge tone="danger" label={`${item.incomplete_count} incomplete`} />
        {:else if item.unpriced_count > 0}
          <StatusBadge tone="warning" label={`${item.unpriced_count} unpriced`} />
        {:else}
          <StatusBadge tone="success" label="Complete" />
        {/if}
      </td>
      {#if showRequestLinks}
        {@const requestsHref = usageRowRequestsHref(applied.dimension, item.dimension, applied)}
        <td class="num">
          {#if requestsHref}
            <a class="requests-link" href={requestsHref} aria-label={`View requests for ${item.dimension}`}>
              View requests
            </a>
          {:else}
            —
          {/if}
        </td>
      {/if}
    {/snippet}
    {#snippet detail(item, index)}
      {#if isRowExpanded(item.dimension)}
        {@const rowEstimate = presentEstimate(item)}
        {@const rowTelemetry = showTelemetryColumns ? telemetryByDimension.get(item.dimension) : undefined}
        {@const rowFeedback = showFeedbackColumns ? feedbackByDimension.get(item.dimension) : undefined}
        <tr id={`usage-breakdown-detail-${index}`} class="detail-row">
          <td colspan={breakdownColspan}>
            <dl class="breakdown-details">
              {#if showTelemetryColumns}
                <div>
                  <dt>Mean latency</dt>
                  <dd>
                    {#if telemetryBreakdownPending}
                      <div class="telemetry-skeleton"><Skeleton inline silent label="Loading mean latency…" /></div>
                    {:else if telemetryBreakdownUnavailable}
                      <span class="muted">Unavailable</span>
                    {:else}
                      {rowTelemetry ? formatLatency(rowTelemetry.mean_latency_ms) : '—'}
                    {/if}
                  </dd>
                </div>
                <div>
                  <dt>p50 latency</dt>
                  <dd>
                    {#if telemetryBreakdownPending}
                      <div class="telemetry-skeleton"><Skeleton inline silent label="Loading p50 latency…" /></div>
                    {:else if telemetryBreakdownUnavailable}
                      <span class="muted">Unavailable</span>
                    {:else}
                      {rowTelemetry ? formatLatency(rowTelemetry.p50_latency_ms) : '—'}
                    {/if}
                  </dd>
                </div>
                <div>
                  <dt>p95 TTFT</dt>
                  <dd>
                    {#if telemetryBreakdownPending}
                      <div class="telemetry-skeleton"><Skeleton inline silent label="Loading p95 TTFT…" /></div>
                    {:else if telemetryBreakdownUnavailable}
                      <span class="muted">Unavailable</span>
                    {:else}
                      {rowTelemetry ? formatLatency(rowTelemetry.p95_ttft_ms) : '—'}
                    {/if}
                  </dd>
                </div>
              {/if}
              {#if showFeedbackColumns}
                <div>
                  <dt>Feedback entries</dt>
                  <dd>
                    {#if feedbackBreakdownPending}
                      <div class="telemetry-skeleton"><Skeleton inline silent label="Loading feedback entries…" /></div>
                    {:else if feedbackBreakdownUnavailable}
                      <span class="muted">Unavailable</span>
                    {:else}
                      {rowFeedback && rowFeedback.feedback_count > 0 ? formatCompact(rowFeedback.feedback_count) : '—'}
                    {/if}
                  </dd>
                </div>
              {/if}
              <div>
                <dt>Cached input</dt>
                <dd>{formatCompact(item.cached_input_tokens)}</dd>
              </div>
              <div>
                <dt>Cache write</dt>
                <dd>{formatCompact(item.cache_write_input_tokens)}</dd>
              </div>
              <div>
                <dt>Audio tokens</dt>
                <dd>{formatCompact(item.audio_input_tokens)} / {formatCompact(item.audio_output_tokens)}</dd>
              </div>
              <div>
                <dt>Image tokens</dt>
                <dd>{formatCompact(item.image_input_tokens)} / {formatCompact(item.image_output_tokens)}</dd>
              </div>
              <div>
                <dt>Allocated commitment</dt>
                <dd>{formatCost(item.allocated_commitment, item.currency)}</dd>
              </div>
              <div>
                <dt>Estimated / reported input</dt>
                <dd>{rowEstimate.comparison}</dd>
              </div>
              <div>
                <dt>Estimate error</dt>
                <dd>{rowEstimate.error}</dd>
              </div>
            </dl>
          </td>
        </tr>
      {/if}
    {/snippet}
  </QueryTable>
</section>

<style>
  .secondary-disclosure {
    margin-top: 0.75rem;
  }

  .breakdown-badges {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    flex-wrap: wrap;
  }

  .telemetry-summary-section,
  .feedback-summary-section {
    margin-top: 0.75rem;
  }

  .telemetry-state {
    padding: var(--pad-card);
  }

  .telemetry-callout + .metric-grid.telemetry-metrics,
  .telemetry-callout + .metric-grid.feedback-metrics {
    margin-top: 0.75rem;
  }

  .metric-card-header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.375rem 0.75rem;
  }

  .metric-card-header p {
    margin: 0;
  }

  .feedback-score-row {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    margin-top: 0.375rem;
  }

  .feedback-card-action {
    margin-top: 0.5rem;
  }

  .distribution-polarity {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    font-variant-numeric: tabular-nums;
  }

  .distribution-list {
    display: flex;
    flex-direction: column;
    gap: 0.375rem;
    margin: 0.625rem 0 0;
    padding: 0;
    list-style: none;
    font-size: var(--text-caption);
    font-variant-numeric: tabular-nums;
  }

  .distribution-row {
    display: grid;
    grid-template-columns: 5.5rem minmax(0, 1fr) 2.75rem;
    align-items: center;
    gap: 0.5rem;
  }

  .distribution-label {
    color: var(--foreground-muted);
    white-space: nowrap;
  }

  .distribution-track {
    display: block;
    height: 0.5rem;
    overflow: hidden;
    border-radius: var(--radius-pill);
    background: var(--surface-subtle);
  }

  .distribution-bar {
    display: block;
    height: 100%;
    border-radius: var(--radius-pill);
  }

  .distribution-bar-negative {
    background: var(--danger);
  }

  .distribution-bar-neutral {
    background: var(--border-strong);
  }

  .distribution-bar-positive {
    background: var(--success);
  }

  .distribution-count {
    text-align: right;
    color: var(--foreground);
    font-weight: 500;
  }

  .breakdown-callout {
    margin-bottom: 0.75rem;
  }

  .telemetry-skeleton {
    display: inline-block;
    width: 4rem;
    vertical-align: middle;
  }

  .metric-grid.secondary-metrics,
  .metric-grid.telemetry-metrics,
  .metric-grid.feedback-metrics {
    margin-top: 0;
  }

  @media (min-width: 64.0625rem) {
    .metric-grid.secondary-metrics,
    .metric-grid.telemetry-metrics {
      grid-template-columns: repeat(3, minmax(0, 1fr));
    }
    .metric-grid.feedback-metrics {
      grid-template-columns: minmax(0, 1fr) minmax(0, 1.6fr);
    }
  }

  .usage-metrics small {
    display: block;
    margin-top: 0.5rem;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .row-expand-icon {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    transform: rotate(-90deg);
    transition: transform var(--duration-popover) var(--ease-out);
  }

  .row-expand-icon.expanded {
    transform: rotate(0deg);
  }

  .detail-row {
    height: auto;
  }

  .detail-row td {
    padding: 0.875rem 1rem;
    background: var(--surface-subtle);
  }

  .breakdown-details {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 13rem), 1fr));
    gap: 0.625rem 1.5rem;
    margin: 0;
    font-size: var(--text-caption);
  }

  @media (min-width: 64.0625rem) {
    .breakdown-details {
      grid-template-columns: repeat(4, minmax(0, 1fr));
    }
  }

  .breakdown-details > div {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: 0.375rem;
    min-width: 0;
  }

  .breakdown-details dt {
    color: var(--foreground-muted);
    font-weight: 400;
  }

  .breakdown-details dt::after {
    content: ':';
  }

  .breakdown-details dd {
    margin: 0;
    color: var(--foreground);
    font-weight: 500;
    font-variant-numeric: tabular-nums;
  }
  .dimension-cell {
    max-width: clamp(14.5rem, 19.5vw, 18rem);
    white-space: nowrap;
  }

  .dimension-cell-content {
    display: flex;
    align-items: center;
    gap: 0.25rem;
    max-width: clamp(14rem, 19vw, 17.5rem);
    min-width: 0;
  }

  .dimension-cell-content :global(.row-expand-toggle) {
    flex: none;
    margin-inline-start: -0.375rem;
  }

  .dimension-cell-content :global(.entity-ref) {
    flex: 0 1 auto;
    min-width: 0;
    max-width: 100%;
  }

  @media (max-width: 40rem) {
    .dimension-cell-content {
      max-width: 100%;
    }
  }
</style>
