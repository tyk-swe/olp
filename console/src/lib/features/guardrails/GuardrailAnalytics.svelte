<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import type { Definition } from '#lib/domain/guardrails/api.js';
  import { guardrailOptions, projectOptions, routeSlugOptions } from '#lib/domain/options.js';
  import {
    guardrailAnalytics,
    guardrailAnalyticsBreakdown,
    type GuardrailAnalyticsFilters,
    type GuardrailBreakdownDimension
  } from '#lib/domain/usage/api.js';
  import {
    dateTimeLocalValue,
    formatCompact,
    formatDate,
    formatDay,
    formatInteger,
    formatLatency,
    formatPercent
  } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import {
    buildRequestExplorerHref,
    createDefaultAnalyticsDraft,
    draftToAnalyticsFilters,
    GUARDRAIL_ACTION_OPTIONS,
    GUARDRAIL_DIMENSION_ITEMS,
    GUARDRAIL_OUTCOME_BY_KEY,
    GUARDRAIL_OUTCOME_META,
    GUARDRAIL_PHASE_OPTIONS,
    RANGE_PRESET_HOURS,
    type GuardrailAnalyticsChartMetric,
    type GuardrailAnalyticsDraft,
    type GuardrailAnalyticsRangePreset,
    type GuardrailOutcomeKey
  } from './guardrailAnalyticsState.js';

  let { definitions = [] }: { definitions?: Definition[] } = $props();

  const RANGE_PRESETS = [
    { value: '24h', label: '24h' },
    { value: '7d', label: '7d' },
    { value: '30d', label: '30d' },
    { value: '90d', label: '90d' }
  ] as const;

  const GRANULARITY_ITEMS = [
    { value: 'hour', label: 'Hourly' },
    { value: 'day', label: 'Daily' }
  ] as const;

  const CHART_METRIC_ITEMS = [
    { value: 'triggered', label: 'Triggered' },
    { value: 'evaluated', label: 'Evaluated' },
    { value: 'trigger_rate', label: 'Trigger rate' },
    { value: 'p95_latency', label: 'p95 latency' }
  ] as const;

  const OUTCOME_SELECT_OPTIONS = GUARDRAIL_OUTCOME_META.map((item) => ({ value: item.key, label: item.label }));

  const initialDraft = createDefaultAnalyticsDraft('7d');
  const initialApplied = draftToAnalyticsFilters(initialDraft).filters!;

  let draft = $state<GuardrailAnalyticsDraft>(initialDraft);
  let appliedFilters = $state<GuardrailAnalyticsFilters>(initialApplied);
  let appliedGranularity = $state<'hour' | 'day'>(initialDraft.granularity);
  let dimension = $state<GuardrailBreakdownDimension>('guardrail_id');
  let chartMetric = $state<GuardrailAnalyticsChartMetric>('triggered');
  let validationError = $state<string | null>(null);

  const definitionNames = $derived(new Map(definitions.map((def) => [def.id, def.name])));

  const analyticsQuery = createQuery(() => {
    const filters = appliedFilters;
    const granularity = appliedGranularity;
    return {
      queryKey: ['guardrails', 'analytics', filters, granularity] as const,
      queryFn: ({ signal }) => guardrailAnalytics(filters, granularity, signal)
    };
  });

  const breakdownQuery = createQuery(() => {
    const filters = appliedFilters;
    const dim = dimension;
    return {
      queryKey: ['guardrails', 'analytics-breakdown', filters, dim] as const,
      queryFn: ({ signal }) => guardrailAnalyticsBreakdown(filters, dim, signal)
    };
  });

  const coverage = $derived(analyticsQuery.data?.coverage ?? breakdownQuery.data?.coverage ?? null);
  const showRetentionNotice = $derived(Boolean(coverage && !coverage.range_complete));
  const hasActiveFilters = $derived(
    Boolean(
      appliedFilters.route ||
      appliedFilters.project_id ||
      appliedFilters.guardrail_id ||
      appliedFilters.outcome ||
      appliedFilters.phase ||
      appliedFilters.action
    )
  );

  const series = $derived(analyticsQuery.data?.items ?? []);
  const chartValues = $derived(
    series.map((point) => {
      switch (chartMetric) {
        case 'evaluated':
          return point.evaluated_request_count;
        case 'trigger_rate':
          return point.trigger_rate;
        case 'p95_latency':
          return point.p95_latency_ms ?? 0;
        default:
          return point.triggered_count;
      }
    })
  );
  const chartMax = $derived(Math.max(...chartValues, chartMetric === 'trigger_rate' ? 0.01 : 1));

  function formatChartValue(value: number): string {
    switch (chartMetric) {
      case 'trigger_rate':
        return formatPercent(value);
      case 'p95_latency':
        return formatLatency(value);
      default:
        return formatInteger(value);
    }
  }

  function formatBucketLabel(bucket: string): string {
    return appliedGranularity === 'day' ? formatDay(bucket) : formatDate(bucket);
  }

  function selectPreset(value: string) {
    const preset = value as Exclude<GuardrailAnalyticsRangePreset, 'custom'>;
    const now = new Date();
    const start = new Date(now.valueOf() - RANGE_PRESET_HOURS[preset] * 3600_000);
    draft.preset = preset;
    draft.start = dateTimeLocalValue(start);
    draft.end = dateTimeLocalValue(now);
    draft.granularity = preset === '24h' ? 'hour' : 'day';
    applyFilters();
  }

  function applyFilters(event?: SubmitEvent) {
    event?.preventDefault();
    const { filters, error } = draftToAnalyticsFilters(draft);
    validationError = error;
    if (!filters) return;
    appliedFilters = filters;
    appliedGranularity = draft.granularity;
  }

  function resetFilters() {
    const next = createDefaultAnalyticsDraft('7d');
    draft = next;
    validationError = null;
    const { filters } = draftToAnalyticsFilters(next);
    if (filters) {
      appliedFilters = filters;
      appliedGranularity = next.granularity;
    }
  }

  // Requests can filter by check and outcome, but not phase, action or category.
  const canDrillDown = $derived(!appliedFilters.phase && !appliedFilters.action);

  function drilldownHref(overrides: { guardrailId?: string; guardrailOutcome?: string } = {}): string {
    return buildRequestExplorerHref({
      start: appliedFilters.start,
      end: appliedFilters.end,
      route: appliedFilters.route,
      projectId: appliedFilters.project_id,
      guardrailId: overrides.guardrailId ?? appliedFilters.guardrail_id,
      guardrailOutcome: overrides.guardrailOutcome ?? appliedFilters.outcome
    });
  }

  function dimensionLabel(value: string): { primary: string; secondary?: string } {
    if (dimension === 'guardrail_id') {
      const name = definitionNames.get(value);
      return name ? { primary: name, secondary: value } : { primary: value };
    }
    if (dimension === 'outcome') {
      const meta = GUARDRAIL_OUTCOME_BY_KEY[value as GuardrailOutcomeKey];
      return { primary: meta?.label ?? value };
    }
    return { primary: value };
  }

  function rowDrilldownHref(dimValue: string): string | null {
    if (!canDrillDown) return null;
    if (dimension === 'guardrail_id') {
      return drilldownHref({ guardrailId: dimValue });
    }
    if (dimension === 'outcome') {
      return drilldownHref({ guardrailOutcome: dimValue });
    }
    return null;
  }
</script>

<div class="analytics-stack">
  <form novalidate class="card report-filters" aria-label="Guardrail analytics filters" onsubmit={applyFilters}>
    <div class="filter-strip">
      <SegmentedRadioGroup
        label="Time range"
        name="guardrail_range_preset"
        value={draft.preset === 'custom' ? '' : draft.preset}
        items={RANGE_PRESETS}
        onChange={selectPreset}
      />
      <SegmentedRadioGroup
        label="Granularity"
        name="guardrail_granularity"
        value={draft.granularity}
        items={GRANULARITY_ITEMS}
        onChange={(value) => {
          draft.granularity = value as 'hour' | 'day';
          applyFilters();
        }}
      />
    </div>

    <div class="form-grid analytics-filter-grid">
      <DateTimeField
        label="From"
        name="start"
        bind:value={draft.start}
        oninput={() => {
          draft.preset = 'custom';
        }}
      />
      <DateTimeField
        label="To"
        name="end"
        bind:value={draft.end}
        oninput={() => {
          draft.preset = 'custom';
        }}
      />
      <FormField label="Route">
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            name="route"
            source={routeSlugOptions}
            emptyLabel="All routes"
            placeholder="All routes"
            bind:value={draft.route}
          />
        {/snippet}
      </FormField>
      <FormField label="Guardrail check">
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            name="guardrail_id"
            source={guardrailOptions}
            emptyLabel="All checks"
            placeholder="All checks"
            bind:value={draft.guardrailId}
          />
        {/snippet}
      </FormField>
      <SelectField
        label="Outcome"
        name="outcome"
        placeholder="Any outcome"
        options={OUTCOME_SELECT_OPTIONS}
        bind:value={draft.outcome}
      />
      <SelectField
        label="Phase"
        name="phase"
        placeholder="Any phase"
        options={GUARDRAIL_PHASE_OPTIONS}
        bind:value={draft.phase}
      />
      <SelectField
        label="Action"
        name="action"
        placeholder="Any action"
        options={GUARDRAIL_ACTION_OPTIONS}
        bind:value={draft.action}
      />
      <FormField label="Project">
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            name="project_id"
            source={projectOptions}
            emptyLabel="All projects"
            placeholder="All projects"
            bind:value={draft.projectId}
          />
        {/snippet}
      </FormField>
    </div>

    {#if validationError}
      <Callout tone="danger">{validationError}</Callout>
    {/if}

    <FormActions submit="Apply" onCancel={resetFilters} cancelLabel="Reset">
      <Button
        onclick={() => {
          void analyticsQuery.refetch();
          void breakdownQuery.refetch();
        }}
        busy={analyticsQuery.isFetching || breakdownQuery.isFetching}
      >
        Refresh
      </Button>
    </FormActions>
  </form>

  {#if showRetentionNotice && coverage}
    <Callout tone="info">
      Guardrail analytics covers the last {coverage.retention_days} days of retained raw request history (since
      {formatDate(coverage.retained_since)}). Earlier buckets in this range may be incomplete or empty.
    </Callout>
  {/if}

  {#if analyticsQuery.isPending}
    <div class="card">
      <Skeleton label="Loading guardrail analytics…" />
    </div>
  {:else if analyticsQuery.isError}
    <Callout tone="danger">
      {errorMessage(analyticsQuery.error, 'Guardrail analytics could not be loaded.')}
      {#snippet actions()}
        <Button small onclick={() => analyticsQuery.refetch()}>Try again</Button>
      {/snippet}
    </Callout>
  {:else if analyticsQuery.data}
    {@const summary = analyticsQuery.data.summary}
    <section class="summary-grid" aria-label="Guardrail analytics summary">
      <div class="card metric-card">
        <span class="metric-label">Evaluated requests</span>
        <strong class="metric-value">{formatInteger(summary.evaluated_request_count)}</strong>
        <span class="metric-sub">{formatInteger(summary.decision_count)} decisions</span>
      </div>
      <div class="card metric-card">
        <span class="metric-label">Triggered decisions</span>
        <strong class="metric-value">{formatInteger(summary.triggered_count)}</strong>
        <span class="metric-sub">{formatInteger(summary.triggered_request_count)} requests</span>
      </div>
      <div class="card metric-card">
        <span class="metric-label">Trigger rate</span>
        <strong class="metric-value">{formatPercent(summary.trigger_rate)}</strong>
        <span class="metric-sub">of evaluated requests</span>
      </div>
      <div class="card metric-card">
        <span class="metric-label">Guardrail latency (p50 / p95)</span>
        <strong class="metric-value">
          {formatLatency(summary.p50_latency_ms)} / {formatLatency(summary.p95_latency_ms)}
        </strong>
        <span class="metric-sub">Mean {formatLatency(summary.mean_latency_ms)}</span>
      </div>
    </section>

    <section class="card outcome-section" aria-label="Outcome breakdown">
      <div class="section-header">
        <h2>Outcome breakdown</h2>
        {#if canDrillDown}<span class="muted">Select an outcome to inspect matching requests</span>{/if}
      </div>
      <div class="outcome-grid">
        {#each GUARDRAIL_OUTCOME_META as meta (meta.key)}
          {@const count = summary.outcomes[meta.key]}
          {#snippet outcomeTile()}
            <StatusBadge tone={meta.tone} label={meta.label} />
            <strong class="outcome-count">{formatInteger(count)}</strong>
            <span class="outcome-share">
              {summary.decision_count > 0 ? formatPercent(count / summary.decision_count) : '0%'}
            </span>
          {/snippet}
          {#if canDrillDown && count > 0}
            <a class="outcome-tile" href={drilldownHref({ guardrailOutcome: meta.key })}>
              {@render outcomeTile()}
            </a>
          {:else}
            <div class="outcome-tile" class:outcome-empty={count === 0}>{@render outcomeTile()}</div>
          {/if}
        {/each}
      </div>
    </section>

    <figure class="card trend-card" aria-labelledby="guardrail-trend-title">
      <figcaption class="section-header">
        <h2 id="guardrail-trend-title">Guardrail trend</h2>
        <SegmentedRadioGroup
          label="Trend metric"
          name="guardrail_trend_metric"
          value={chartMetric}
          items={CHART_METRIC_ITEMS}
          hideLabel
          onChange={(value) => {
            chartMetric = value as GuardrailAnalyticsChartMetric;
          }}
        />
      </figcaption>
      {#if series.length === 0}
        <EmptyState title="No guardrail decisions in this range">
          Adjust the time window or filters to inspect guardrail evaluations.
        </EmptyState>
      {:else}
        <div class="chart-frame">
          <svg
            class="trend-svg"
            viewBox={`0 0 ${Math.max(series.length * 36, 360)} 180`}
            role="img"
            aria-label="Guardrail analytics time-series chart"
          >
            {#each series as point, index (point.bucket)}
              {@const value = chartValues[index]}
              {@const barHeight = Math.max(value > 0 ? 4 : 0, Math.round((value / chartMax) * 140))}
              {@const x = index * 36 + 8}
              {@const y = 156 - barHeight}
              <g>
                <rect class="trend-bar" {x} {y} width="20" height={barHeight} rx="3">
                  <title>{formatBucketLabel(point.bucket)}: {formatChartValue(value)}</title>
                </rect>
              </g>
            {/each}
            <line x1="0" y1="156" x2={Math.max(series.length * 36, 360)} y2="156" class="trend-axis" />
          </svg>
          <div class="chart-axis-labels">
            <span>{formatBucketLabel(series[0].bucket)}</span>
            <span>Max: {formatChartValue(chartMax)}</span>
            <span>{formatBucketLabel(series[series.length - 1].bucket)}</span>
          </div>
        </div>
      {/if}
    </figure>
  {/if}

  <section class="card breakdown-section" aria-label="Guardrail breakdown">
    <div class="section-header">
      <h2>Breakdown</h2>
      <SegmentedRadioGroup
        label="Breakdown dimension"
        name="guardrail_breakdown_dimension"
        value={dimension}
        items={GUARDRAIL_DIMENSION_ITEMS}
        hideLabel
        onChange={(value) => {
          dimension = value as GuardrailBreakdownDimension;
        }}
      />
    </div>

    <QueryTable
      query={breakdownQuery}
      rows={breakdownQuery.data?.items}
      key={(item) => item.dimension}
      label="Guardrail breakdown"
      loading="Loading guardrail breakdown…"
      errorTitle="Guardrail breakdown could not be loaded."
      emptyTitle="No guardrail breakdown data"
      emptyText="No retained guardrail decisions matched the current filters."
      filtering={hasActiveFilters}
      keepOnRefreshError
      columns={[
        GUARDRAIL_DIMENSION_ITEMS.find((item) => item.value === dimension)?.label ?? 'Item',
        { label: 'Evaluated', num: true },
        { label: 'Triggered', num: true },
        { label: 'Trigger rate', num: true },
        { label: 'p50', num: true },
        { label: 'p95', num: true },
        'Outcomes'
      ]}
    >
      {#snippet row(item)}
        {@const label = dimensionLabel(item.dimension)}
        {@const href = rowDrilldownHref(item.dimension)}
        <td>
          {#if href}
            <a class="drilldown-link" {href}>
              <span>{label.primary}</span>
              {#if label.secondary}
                <span class="mono secondary-id">{label.secondary}</span>
              {/if}
            </a>
          {:else}
            <span>{label.primary}</span>
          {/if}
        </td>
        <td class="num">{formatCompact(item.evaluated_request_count)}</td>
        <td class="num">{formatCompact(item.triggered_count)}</td>
        <td class="num">{formatPercent(item.trigger_rate)}</td>
        <td class="num">{formatLatency(item.p50_latency_ms)}</td>
        <td class="num">{formatLatency(item.p95_latency_ms)}</td>
        <td>
          <div class="outcome-pills">
            {#each GUARDRAIL_OUTCOME_META as meta (meta.key)}
              {@const count = item.outcomes[meta.key]}
              {#if count > 0}
                {#if href}
                  <a
                    class="outcome-pill-link"
                    href={drilldownHref({
                      guardrailId: dimension === 'guardrail_id' ? item.dimension : undefined,
                      guardrailOutcome: meta.key
                    })}
                  >
                    <StatusBadge tone={meta.tone} label={`${meta.label}: ${formatCompact(count)}`} />
                  </a>
                {:else}
                  <StatusBadge tone={meta.tone} label={`${meta.label}: ${formatCompact(count)}`} />
                {/if}
              {/if}
            {/each}
          </div>
        </td>
      {/snippet}
    </QueryTable>
  </section>
</div>

<style>
  .analytics-stack {
    display: flex;
    flex-direction: column;
    gap: var(--space);
  }
  .filter-strip {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-end;
    justify-content: space-between;
    gap: 0.75rem 1rem;
    padding-bottom: 0.875rem;
    border-bottom: 1px solid var(--border);
  }
  .analytics-filter-grid {
    margin-top: 0.875rem;
  }
  .summary-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(13rem, 1fr));
    gap: var(--space);
  }
  .metric-card {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
  }
  .metric-label {
    font-size: 0.8125rem;
    color: var(--foreground-muted);
  }
  .metric-value {
    font-size: 1.375rem;
    font-variant-numeric: tabular-nums;
  }
  .metric-sub {
    font-size: 0.8125rem;
    color: var(--foreground-muted);
  }
  .section-header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem 1rem;
    margin-bottom: 0.875rem;
  }
  .section-header h2 {
    margin: 0;
    font-size: 1rem;
  }
  .outcome-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(9.5rem, 1fr));
    gap: 0.625rem;
  }
  .outcome-tile {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
    padding: 0.625rem 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    text-decoration: none;
    color: inherit;
    transition: border-color 0.15s ease;
  }
  a.outcome-tile:hover {
    border-color: var(--border-strong);
  }
  .outcome-empty {
    opacity: 0.65;
  }
  .outcome-count {
    font-size: 1.125rem;
    font-variant-numeric: tabular-nums;
  }
  .outcome-share {
    font-size: 0.75rem;
    color: var(--foreground-muted);
  }
  .trend-card {
    margin: 0;
  }
  .chart-frame {
    overflow-x: auto;
  }
  .trend-svg {
    display: block;
    width: 100%;
    min-width: 22rem;
    height: 11.25rem;
  }
  .trend-bar {
    fill: var(--chart);
  }
  .trend-axis {
    stroke: var(--border);
    stroke-width: 1;
  }
  .chart-axis-labels {
    display: flex;
    justify-content: space-between;
    gap: 0.5rem;
    margin-top: 0.375rem;
    font-size: 0.75rem;
    color: var(--foreground-muted);
  }
  .drilldown-link {
    display: inline-flex;
    flex-direction: column;
    gap: 0.125rem;
    color: var(--primary);
    text-decoration: none;
  }
  .drilldown-link:hover {
    text-decoration: underline;
  }
  .secondary-id {
    font-size: 0.75rem;
    color: var(--foreground-muted);
  }
  .outcome-pills {
    display: flex;
    flex-wrap: wrap;
    gap: 0.375rem;
  }
  .outcome-pill-link {
    text-decoration: none;
  }
  .num {
    text-align: right;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  }
</style>
