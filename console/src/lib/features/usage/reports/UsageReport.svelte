<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import EntityLink from '#lib/components/EntityLink.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { apiKeyQueries } from '#lib/domain/api-keys/api.js';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { providerQueries } from '#lib/domain/providers/api.js';
  import { routeQueries } from '#lib/domain/routes/api.js';
  import UsageChart from './UsageChart.svelte';
  import UnpricedBreakdown from './UnpricedBreakdown.svelte';
  import { presentEstimate } from './estimatePresentation.js';
  import { isUsageDimensionSentinel, usageRowRequestsHref } from './usageLinks.js';
  import { formatCompact, formatCost } from '#lib/format.js';
  import type { UsagePoint, UsageSummary } from '#lib/domain/usage/api.js';
  import type { usageBreakdown } from '#lib/features/usage/usage.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { dimensionLabels, type UsageState } from './usageState.js';

  type Report = {
    summary: UsageSummary;
    points: UsagePoint[];
    breakdown: Awaited<ReturnType<typeof usageBreakdown>>['items'];
  };

  let { report, applied }: { report: Pick<Report, 'summary' | 'points' | 'breakdown'>; applied: UsageState } = $props();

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
</script>

<section class="metric-grid usage-metrics" aria-label="Usage summary">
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
    <p>Input estimate error</p>
    <strong>{estimate.error}</strong>
    <small>
      {estimate.note}{#if estimate.hasSample}
        {estimate.comparison} estimated / reported input across {estimate.sample}
        that had both.{/if}
    </small>
  </article>
</section>

<UsageChart
  points={report.points}
  granularity={applied.granularity}
  title={applied.granularity === 'day' ? 'Requests per day' : 'Requests per hour'}
/>

<UnpricedBreakdown filters={applied.filters} />

<section class="section" aria-labelledby="breakdown-title">
  <div class="section-heading">
    <h2 id="breakdown-title">
      {dimensionLabel} breakdown{applied.dimension === 'attribution'
        ? ` (${applied.filters.attribution_key ?? ''})`
        : ''}
    </h2>
    <StatusBadge label={`Top ${report.breakdown.length}`} />
  </div>
  <QueryTable
    emptyText="Choose a wider time range or remove filters."
    rows={report.breakdown}
    key={(item) => item.dimension}
    emptyTitle="No usage in this time range"
    label="Usage breakdown"
    caption={`Usage breakdown by ${dimensionLabel}`}
    columns={[
      dimensionLabel,
      { label: 'Requests', num: true },
      { label: 'Input tokens', num: true },
      { label: 'Cached input', num: true },
      { label: 'Cache write', num: true },
      { label: 'Output tokens', num: true },
      { label: 'Audio tokens', num: true },
      { label: 'Image tokens', num: true },
      { label: 'Allocated commitment', num: true },
      { label: 'Estimated / reported input', num: true },
      { label: 'Estimate error', num: true },
      { label: 'Estimated cost', num: true },
      { label: 'Charge', num: true },
      'Completeness',
      ...(canViewRequests ? [{ label: 'Actions', num: true }] : [])
    ]}
  >
    {#snippet row(item)}
      {@const rowEstimate = presentEstimate(item)}
      {@const target = dimensionTarget(item.dimension)}
      <td class="dimension-cell">
        <EntityLink
          kind={target.kind}
          id={target.id}
          label={target.label}
          strong
          copy={Boolean(target.copyValue)}
          copyValue={target.copyValue}
          copyAriaLabel={target.copyAriaLabel}
        />
      </td>
      <td class="num">{formatCompact(item.request_count)}</td>
      <td class="num">{formatCompact(item.input_tokens)}</td>
      <td class="num">{formatCompact(item.cached_input_tokens)}</td>
      <td class="num">{formatCompact(item.cache_write_input_tokens)}</td>
      <td class="num">{formatCompact(item.output_tokens)}</td>
      <td class="num">
        {formatCompact(item.audio_input_tokens)} / {formatCompact(item.audio_output_tokens)}
      </td>
      <td class="num">
        {formatCompact(item.image_input_tokens)} / {formatCompact(item.image_output_tokens)}
      </td>
      <td class="num">
        {formatCost(item.allocated_commitment, item.currency)}
      </td>
      <td class="num">{rowEstimate.comparison}</td>
      <td class="num">{rowEstimate.error}</td>
      <td class="num">
        {formatCost(item.estimated_cost, item.currency)}
      </td>
      <td class="num">
        {formatCost(item.charge, item.currency)}{#if item.uncharged_attempt_count > 0}
          <StatusBadge tone="warning" label={String(item.uncharged_attempt_count)} />
        {/if}
      </td>
      <td>
        {#if item.incomplete_count > 0}
          <StatusBadge tone="danger" label={`${item.incomplete_count} incomplete`} />
        {:else if item.unpriced_count > 0}
          <StatusBadge tone="warning" label={`${item.unpriced_count} unpriced`} />
        {:else}
          <StatusBadge tone="success" label="Complete" />
        {/if}
      </td>
      {#if canViewRequests}
        <td class="num">
          <a class="requests-link" href={usageRowRequestsHref(applied.dimension, item.dimension, applied)}>
            View requests
          </a>
        </td>
      {/if}
    {/snippet}
  </QueryTable>
</section>

<style>
  @media (min-width: 64.0625rem) {
    .metric-grid.usage-metrics {
      grid-template-columns: repeat(5, minmax(0, 1fr));
    }
  }
  .usage-metrics small {
    display: block;
    margin-top: 0.5rem;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .dimension-cell {
    white-space: nowrap;
  }
  .dimension-cell :global(.entity-ref) {
    flex-wrap: nowrap;
  }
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
