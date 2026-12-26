<script lang="ts">
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { formatInteger, stateTitle } from '#lib/format.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import type { components } from '#lib/management/schema.js';
  import type { UsageFilters } from '#lib/domain/usage/api.js';
  import { unpricedBreakdown } from '#lib/features/usage/usage.js';
  import { usageKeys } from '#lib/features/usage/usage.js';
  import { providerQueries } from '#lib/domain/providers/api.js';

  let { filters }: { filters: UsageFilters } = $props();
  const access = useRole();
  const report = createQuery(() => ({
    queryKey: usageKeys.unpriced(filters),
    queryFn: ({ signal, queryKey }) => unpricedBreakdown(queryKey[2], signal)
  }));
  const providers = createQuery(() => ({
    ...providerQueries.all(),
    enabled: Boolean(report.data?.items.length) && access.allows('GET /api/v1/providers')
  }));
  const providerNames = $derived(Object.fromEntries((providers.data ?? []).map(({ id, name }) => [id, name])));
  const causes: Record<components['schemas']['UnpricedBreakdownItem']['cause'], string> = {
    no_applicable_price: 'No applicable price',
    missing_price_component: 'Missing price component',
    incomplete_usage: 'Incomplete upstream usage'
  };
</script>

<section class="section" aria-labelledby="unpriced-breakdown-title">
  <h2 id="unpriced-breakdown-title">Unpriced attempts</h2>
  <QueryTable
    emptyText="All attempts in the selected period have a price."
    query={report}
    rows={report.data?.items}
    key={(row) => `${row.provider_id}:${row.operation}:${row.cause}:${row.model}`}
    loading="Loading unpriced attempts…"
    emptyTitle="No unpriced attempts"
    compact
    label="Unpriced attempts by provider, model, operation and cause"
    columns={[
      'Provider',
      'Model',
      'Operation',
      'Cause',
      { label: 'Attempts', num: true, sort: 'descending' },
      'Inspect'
    ]}
  >
    {#snippet row(item)}
      <td>{providerNames[item.provider_id] ?? item.provider_id}</td>
      <td>{item.model}</td>
      <td>{stateTitle(item.operation)}</td>
      <td>{causes[item.cause]}</td>
      <td class="num">{formatInteger(item.attempt_count)}</td>
      <td>
        {#if item.sample_request_id && access.allows('GET /api/v1/requests/{request_id}')}
          <a class="table-link" href={resolve(`requests/${item.sample_request_id}`)}>
            View request
            <span class="sr-only">for {item.model} ({providerNames[item.provider_id] ?? item.provider_id})</span>
          </a>
        {:else if (item.cause === 'no_applicable_price' || item.cause === 'missing_price_component') && access.globalScope && access.allows('GET /api/v1/pricing/revisions')}
          <a class="table-link" href={resolve('pricing/revisions')}>
            View pricing
            <span class="sr-only">for {item.model} ({providerNames[item.provider_id] ?? item.provider_id})</span>
          </a>
        {:else}
          Unavailable
        {/if}
      </td>
    {/snippet}
  </QueryTable>
</section>
