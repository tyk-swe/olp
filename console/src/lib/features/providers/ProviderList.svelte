<script lang="ts">
  import PageHeader from '#lib/components/PageHeader.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { providerKeys } from '#lib/domain/providers/api.js';

  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import { listProviderPage } from '#lib/domain/providers/api.js';
  import { cursorPaginationProps, resetCursor } from '#lib/listing/pagination.js';
  import { debouncedSearch } from '#lib/listing/search.svelte.js';
  import type { ProviderListState } from './providerPagination';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { stateLabel } from '#lib/format.js';
  import { providerStatus, providerStatusTone } from '#lib/features/providers/providerReadiness.js';

  let { listState = $bindable() }: { listState: ProviderListState } = $props();
  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/providers'));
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
  <label class="search">
    <span class="sr-only">Search connections</span><input
      id="provider-search"
      type="search"
      bind:value={listState.search}
      oninput={() => {
        if (listState.search === '') search.applyNow();
        else search.schedule();
      }}
      placeholder="Name or vendor"
    />
  </label>
</div>

<QueryView
  query={providers}
  loading="Loading providers…"
  updating={providers.isPlaceholderData}
  emptyWhen={providers.data?.items.length === 0 && listState.history.length === 0}
>
  {#snippet empty()}
    <EmptyState title="No providers configured" />
  {/snippet}
  <div class="provider-table stacked-table">
    <ScrollTable label="Providers" busy={providers.isPlaceholderData}>
      <table class="data-table">
        <thead>
          <tr>
            <th>Name</th><th>Provider</th><th>Status</th><th>Models</th><th>Manage</th>
          </tr>
        </thead><tbody>
          {#each providers.data?.items ?? [] as item (item.id)}<tr class="connection">
              <td>
                <a class="table-link" href={resolve(`providers/${item.id}`)}>
                  {item.name}
                </a>
                <br />
                <small class="muted">{item.project_name ?? 'Installation-wide'}</small>
              </td>
              <td class="fact">
                <span class="mobile-label" aria-hidden="true">Provider</span>
                <span>
                  {item.vendor_id ?? 'Custom'}
                  {#if item.vendor_id !== item.kind}<small class="connector-name muted">
                      {stateLabel(item.kind)}
                    </small>{/if}
                </span>
              </td>
              <td class="fact">
                <span class="mobile-label" aria-hidden="true">Status</span>
                <span class="badge {providerStatusTone(item)}">
                  {providerStatus(item)}
                </span>
              </td>
              <td class="fact">
                <span class="mobile-label" aria-hidden="true">Models</span>
                {item.enabled_model_count} enabled
              </td>
              <td class="manage">
                <a class="button button-secondary button-sm" href={resolve(`providers/${item.id}`)}>
                  {canManage ? 'Manage' : 'View'}
                </a>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </ScrollTable>
  </div>
  {#if listState.history.length || providers.data?.nextCursor}
    <CursorPagination
      {...cursorPaginationProps(listState, providers.isPlaceholderData ? null : providers.data?.nextCursor)}
      label="Provider pages"
    />
  {/if}
</QueryView>

<style>
  .search {
    max-width: 30rem;
    flex: 1 1 auto;
  }

  .search input {
    width: 100%;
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

  .mobile-label {
    display: none;
  }

  @media (max-width: 48rem) {
    .connection {
      grid-template-columns: minmax(0, 1fr) auto;
      gap: 0.625rem;
    }
    .manage {
      grid-column: 2;
      grid-row: 1;
    }
    .fact {
      display: flex;
      grid-column: 1 / -1;
      justify-content: space-between;
      align-items: baseline;
      gap: 0.75rem;
      text-align: right;
    }
    .mobile-label {
      display: block;
      flex: none;
      color: var(--foreground-muted);
    }
    .fact .badge {
      white-space: normal;
    }
  }
</style>
