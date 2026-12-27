<script lang="ts">
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { providerKeys } from '#lib/domain/providers/api.js';

  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import { listProviderPage } from '#lib/domain/providers/api.js';
  import { resetCursor } from '#lib/listing/pagination.js';
  import { debouncedSearch } from '#lib/listing/search.svelte.js';
  import type { ProviderListState } from './providerPagination';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { stateLabel } from '#lib/format.js';
  import { providerStatus, providerStatusTone } from '#lib/features/providers/providerReadiness.js';

  let { listState = $bindable() }: { listState: ProviderListState } = $props();
  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/providers'));
  const canImportLiteLLM = $derived(access.allows('POST /api/v1/configuration/import/litellm'));
  const canImportPortkey = $derived(access.allows('POST /api/v1/configuration/import/portkey'));
  function applySearch() {
    if (listState.search === listState.applied) return;
    listState.applied = listState.search;
    resetCursor(listState);
  }
  const search = debouncedSearch(applySearch);
  // A detail visit during the debounce window leaves typed text unapplied;
  // resume the pause on return so the input the operator sees is the search
  // that runs instead of being dropped or applied eagerly.
  if (listState.search !== listState.applied) search.schedule();

  const providers = createQuery(() => {
    const cursor = listState.cursor;
    const applied = listState.applied;
    return {
      queryKey: providerKeys.filteredPage(cursor, applied),
      queryFn: ({ signal }) => listProviderPage(cursor, signal, applied),
      placeholderData: (previous) => previous
    };
  });
</script>

<PageHeader title="Providers">
  {#snippet actions()}
    {#if canManage}<a class="button button-primary" href={resolve('providers/new')}> Add provider </a>
    {/if}
  {/snippet}
</PageHeader>

<div class="toolbar" role="search">
  <InputField
    inline
    id="provider-search"
    class="search"
    label="Search connections"
    type="search"
    bind:value={listState.search}
    oninput={() => {
      if (listState.search === '') search.applyNow();
      else search.schedule();
    }}
    placeholder="Name or vendor"
  />
</div>

<div class="provider-table">
  <QueryTable
    query={providers}
    rows={providers.data?.items}
    key={(item) => item.id}
    label="Providers"
    caption="Configured providers"
    loading="Loading providers…"
    updating={providers.isPlaceholderData}
    busy={providers.isPlaceholderData}
    filtering={Boolean(listState.applied)}
    statusPending={listState.search !== listState.applied}
    itemLabel={['provider', 'providers']}
    emptyWhen={providers.data?.items.length === 0 && listState.history.length === 0}
    emptyTitle={listState.applied ? 'No matching providers' : 'No providers configured'}
    emptyText={listState.applied
      ? 'Try a different search term or clear the filter to view all providers.'
      : 'Connect an upstream model provider to start routing traffic through the gateway.'}
    columns={['Name', 'Provider', 'Status', 'Models', 'Manage']}
    pages={listState.history.length || providers.data?.nextCursor
      ? { state: listState, next: providers.data?.nextCursor, label: 'Provider pages' }
      : undefined}
  >
    {#snippet emptyAction()}
      {#if !listState.applied}
        {#if canManage}
          <a class="button button-primary" href={resolve('providers/new')}>Add provider</a>
        {/if}
        {#if canImportLiteLLM}
          <a class="button button-secondary" href={`${resolve('settings/configuration')}?format=litellm`}>
            Import LiteLLM config
          </a>
        {/if}
        {#if canImportPortkey}
          <a class="button button-secondary" href={`${resolve('settings/configuration')}?format=portkey`}>
            Import Portkey config
          </a>
        {/if}
      {/if}
    {/snippet}
    {#snippet row(item)}
      <td>
        <a class="table-link" href={resolve(`providers/${item.id}`)}>
          {item.name}
        </a>
        <br />
        <small class="muted">{item.project_name ?? 'Installation-wide'}</small>
      </td>
      <td>
        <span>
          {item.vendor_id ?? 'Custom'}
          {#if item.vendor_id !== item.kind}<small class="connector-name muted">
              {stateLabel(item.kind)}
            </small>{/if}
        </span>
      </td>
      <td>
        <StatusBadge tone={providerStatusTone(item)} label={providerStatus(item)} />
      </td>
      <td>
        {item.enabled_model_count} enabled
      </td>
      <td class="manage">
        <a
          class="button button-secondary button-sm"
          href={resolve(`providers/${item.id}`)}
          aria-label={`${canManage ? 'Manage' : 'View'} ${item.name}`}
        >
          {canManage ? 'Manage' : 'View'}
        </a>
      </td>
    {/snippet}
  </QueryTable>
</div>

<style>
  .toolbar :global(.search) {
    max-width: 30rem;
    flex: 1 1 auto;
  }

  .connector-name {
    display: block;
  }

  .provider-table {
    margin-top: 0.75rem;
  }

  .provider-table :global(.scroll-table) {
    margin-top: 0;
  }
</style>
