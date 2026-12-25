<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { formatCompact, formatCost } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { CacheStatistics } from '#lib/features/usage/usage.js';
  import type { CacheResultFilter } from '#lib/features/usage/history/requestListState.js';
  import { usageCacheRequestsHref } from './usageLinks.js';
  import type { UsageState } from './usageState.js';

  const percentFormat = new Intl.NumberFormat('en-US', {
    style: 'percent',
    minimumFractionDigits: 1,
    maximumFractionDigits: 1
  });

  let { query, applied }: { query: CreateQueryResult<CacheStatistics>; applied: UsageState } = $props();

  const role = useRole();
  const canViewRequests = $derived(role.allows('GET /api/v1/requests'));

  function formatHitRate(hitRate: number, requests: number): string {
    if (requests <= 0 || !Number.isFinite(hitRate)) return '—';
    return percentFormat.format(hitRate);
  }

  const outcomes = $derived.by(
    (): Array<{
      key: CacheResultFilter;
      label: string;
      count: number;
      tone: 'success' | 'accent' | 'neutral' | 'warning';
    }> => {
      const stats = query.data;
      if (!stats) return [];
      return [
        { key: 'hit', label: 'Exact hits', count: stats.exact_hits, tone: 'success' },
        { key: 'semantic-hit', label: 'Semantic hits', count: stats.semantic_hits, tone: 'accent' },
        { key: 'miss', label: 'Misses', count: stats.misses, tone: 'neutral' },
        { key: 'bypass', label: 'Bypasses', count: stats.bypasses, tone: 'warning' }
      ];
    }
  );
</script>

<section class="section cache-roi-section" aria-labelledby="response-cache-roi-title">
  <div class="section-heading">
    <div class="heading-group">
      <h2 id="response-cache-roi-title">Response cache ROI</h2>
      <StatusBadge tone="accent" label="Gateway response cache" />
      {#if query.data && !query.data.configured}
        <StatusBadge tone="neutral" label="Not configured" />
      {/if}
    </div>
    {#if query.data && canViewRequests && query.data.hits > 0}
      <a class="requests-link" href={usageCacheRequestsHref('any_hit', applied)}>View all cache hits</a>
    {/if}
  </div>
  <p class="section-help cache-roi-note">
    Gateway response cache hit rate and avoided upstream provider spend for the active filter window. Upstream provider
    prompt-cache tokens remain under Additional metrics and diagnostics.
  </p>

  {#if query.isPending}
    <div class="card cache-roi-state">
      <Skeleton label="Loading response cache metrics…" />
    </div>
  {:else if query.isError}
    <Callout tone="danger">
      {errorMessage(query.error, 'Response cache metrics could not be loaded.')}
      {#snippet actions()}
        <Button small onclick={() => query.refetch()}>Try again</Button>
      {/snippet}
    </Callout>
  {:else if query.data}
    <div class="cache-roi-grid">
      <article class="card metric-card">
        <p>Hit rate</p>
        <strong>{formatHitRate(query.data.hit_rate, query.data.requests)}</strong>
        <small>
          {formatCompact(query.data.hits)} hits of {formatCompact(query.data.requests)} cacheable requests
        </small>
      </article>

      <article class="card metric-card">
        <p>Avoided provider cost</p>
        {#if query.data.avoided_costs.length > 0}
          <div class="avoided-costs">
            {#each query.data.avoided_costs as cost (cost.currency)}
              <strong>{formatCost(cost.amount, cost.currency || undefined)}</strong>
            {/each}
          </div>
          <small>Estimated upstream spend avoided by cached responses</small>
        {:else}
          <strong class="muted">—</strong>
          <small>No avoided provider cost recorded in this window</small>
        {/if}
      </article>

      <article class="card metric-card outcomes-card">
        <p>Cache outcomes</p>
        <div class="outcome-grid">
          {#each outcomes as outcome (outcome.key)}
            {#if canViewRequests}
              <a
                class="outcome-link"
                href={usageCacheRequestsHref(outcome.key, applied)}
                aria-label={`${outcome.label}: ${formatCompact(outcome.count)} requests`}
              >
                <StatusBadge tone={outcome.tone} label={outcome.label} />
                <span class="outcome-count">{formatCompact(outcome.count)}</span>
              </a>
            {:else}
              <div class="outcome-item">
                <StatusBadge tone={outcome.tone} label={outcome.label} />
                <span class="outcome-count">{formatCompact(outcome.count)}</span>
              </div>
            {/if}
          {/each}
        </div>
      </article>
    </div>
  {/if}
</section>

<style>
  .heading-group {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
  }

  .cache-roi-note {
    margin: 0.25rem 0 0.75rem;
  }

  .cache-roi-state {
    padding: var(--pad-card);
  }

  .cache-roi-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 15rem), 1fr));
    gap: 0.75rem;
  }

  @media (min-width: 64.0625rem) {
    .cache-roi-grid {
      grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) minmax(0, 1.5fr);
    }
  }

  .cache-roi-grid .metric-card small {
    display: block;
    margin-top: 0.5rem;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .avoided-costs {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: 0.375rem 0.75rem;
  }

  .outcome-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 0.5rem;
    margin-top: 0.5rem;
  }

  .outcome-link,
  .outcome-item {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    padding: 0.4rem 0.6rem;
    border-radius: var(--radius-item);
    border: 1px solid var(--border);
    background: var(--surface-subtle);
    text-decoration: none;
    color: var(--foreground);
  }

  @media (hover: hover) {
    .outcome-link:hover {
      border-color: var(--border-strong);
      background: var(--surface-hover);
    }
  }

  .outcome-count {
    font-weight: 600;
    font-variant-numeric: tabular-nums;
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
