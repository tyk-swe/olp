<script lang="ts">
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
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
  <QueryView query={report} loading="Loading unpriced attempts…" emptyWhen={!report.data?.items.length} compact>
    {#snippet empty()}
      <EmptyState title="No unpriced attempts">
        All recorded attempts in this range matched an active pricing rule.
      </EmptyState>
    {/snippet}
    <ScrollTable label="Unpriced attempts by provider, model, operation and cause">
      <table class="data-table">
        <caption class="sr-only">Unpriced attempts by provider, model, operation and cause</caption>
        <thead>
          <tr>
            <th scope="col">Provider</th>
            <th scope="col">Model</th>
            <th scope="col">Operation</th>
            <th scope="col">Cause</th>
            <th scope="col" class="num" aria-sort="descending">Attempts</th>
            <th scope="col">Inspect</th>
          </tr>
        </thead>
        <tbody>
          {#each report.data?.items ?? [] as row (`${row.provider_id}:${row.operation}:${row.cause}:${row.model}`)}
            <tr>
              <td>{providerNames[row.provider_id] ?? row.provider_id}</td>
              <td>{row.model}</td>
              <td>{stateTitle(row.operation)}</td>
              <td>{causes[row.cause]}</td>
              <td class="num">{formatInteger(row.attempt_count)}</td>
              <td>
                {#if row.sample_request_id && access.allows('GET /api/v1/requests/{request_id}')}
                  <a class="table-link" href={resolve(`requests/${row.sample_request_id}`)}> View request </a>
                {:else if (row.cause === 'no_applicable_price' || row.cause === 'missing_price_component') && access.globalScope && access.allows('GET /api/v1/pricing/revisions')}
                  <a class="table-link" href={resolve('pricing/revisions')}> View pricing </a>
                {:else}
                  Unavailable
                {/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </ScrollTable>
  </QueryView>
</section>
