<script lang="ts">
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { formatDate, stateLabel, stateTitle } from '#lib/format.js';
  import {
    cursorPaginationProps,
    emptyCursorHistory,
    resetCursor
  } from '#lib/listing/pagination.js';
  import { PROVIDER_RESOURCE_KINDS } from '#lib/management/enums.js';
  import { errorMessage } from '#lib/management/http.js';
  import { DEFAULT_PAGE_SIZE } from '#lib/management/pageSizes.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import AgentResources from './AgentResources.svelte';
  import NativeResources from './NativeResources.svelte';
  import RetainedResourceControls from './RetainedResourceControls.svelte';
  import RetrievalBindings from './RetrievalBindings.svelte';
  import { listProviderResources, type ProviderResourceFilters } from './api';
  import { resourceKeys } from './resourceKeys';

  type ResourceKind = NonNullable<ProviderResourceFilters['kind']>;

  let selectedId = $state<string | null>(null);
  let kind = $state<ResourceKind | ''>('');
  let route = $state('');
  let resourceState = $state('');
  let apiKeyId = $state('');
  let providerId = $state('');

  let applied = $state<Omit<ProviderResourceFilters, 'cursor'>>({
    limit: DEFAULT_PAGE_SIZE
  });
  const paging = $state(emptyCursorHistory());

  const resources = createQuery(() => ({
    queryKey: resourceKeys.page(applied, paging.cursor),
    queryFn: ({ signal }) =>
      listProviderResources({ ...applied, cursor: paging.cursor }, signal),
    placeholderData: keepPreviousData
  }));
  const selected = $derived(
    resources.data?.items.find((item) => item.id === selectedId) ?? null
  );

  function apply(event: SubmitEvent) {
    event.preventDefault();
    applied = {
      limit: DEFAULT_PAGE_SIZE,
      kind: kind || undefined,
      route: route.trim() || undefined,
      state: resourceState.trim() || undefined,
      api_key_id: apiKeyId.trim() || undefined,
      provider_id: providerId.trim() || undefined
    };
    resetCursor(paging);
  }

  function reveal(node: HTMLElement) {
    node.scrollIntoView({ block: 'nearest' });
    node.focus({ preventScroll: true });
  }

  function clear() {
    kind = '';
    route = '';
    resourceState = '';
    apiKeyId = '';
    providerId = '';
    applied = { limit: DEFAULT_PAGE_SIZE };
    resetCursor(paging);
  }
</script>

<PageTitle title="Provider resources" />

<PageHeader
  title="Provider resources"
  description="Inspect resource ownership and settlement, or manage resources with an inference API key."
>
  {#snippet actions()}
    <button
      class="button button-secondary"
      type="button"
      onclick={() => resources.refetch()}
      disabled={resources.isFetching}
      aria-busy={resources.isFetching}
    >
      Refresh
    </button>
  {/snippet}
</PageHeader>
<AgentResources />
<NativeResources />
<RetrievalBindings />
<form
  class="filter-bar"
  aria-label="Provider resource filters"
  onsubmit={apply}
>
  <label class="form-field">
    Kind <select bind:value={kind}>
      <option value="">
        All kinds
      </option>{#each PROVIDER_RESOURCE_KINDS as value (value)}<option {value}>
          {stateTitle(value)}
        </option>{/each}
    </select>
  </label>
  <label class="form-field">
    Route <input bind:value={route} placeholder="All routes" />
  </label>
  <label class="form-field">
    State <input bind:value={resourceState} placeholder="All states" />
  </label>
  <label class="form-field">
    API key ID <input
      bind:value={apiKeyId}
      class="mono"
      placeholder="All keys"
    />
  </label>
  <label class="form-field">
    Provider ID <input
      bind:value={providerId}
      class="mono"
      placeholder="All providers"
    />
  </label>
  <div class="form-actions">
    <button class="button button-secondary" type="submit">
      Apply filters
    </button><button class="button button-quiet" type="button" onclick={clear}>
      Clear
    </button>
  </div>
</form>
{#if selected}{#key selected.id}<div tabindex="-1" use:reveal>
      <RetainedResourceControls
        resource={selected}
        stale={resources.isPlaceholderData}
        changed={() => {
          void resources.refetch();
        }}
      />
    </div>{/key}{/if}
<QueryView
  query={resources}
  loading="Loading provider resources…"
  failure={errorMessage(resources.error, 'Provider resources are unavailable.')}
  updating={resources.isPlaceholderData}
  emptyWhen={resources.data?.items.length === 0 && paging.history.length === 0}
>
  {#snippet empty()}
    <EmptyState title="No provider resources found">
      No provider resources match these filters.
    </EmptyState>
  {/snippet}
  <ScrollTable
    label="Provider resource results"
    busy={resources.isPlaceholderData}
  >
    <table class="data-table">
      <caption class="sr-only">Provider resource mappings</caption><thead>
        <tr>
          <th scope="col">ID</th><th scope="col">Kind</th><th scope="col">
            Route
          </th><th scope="col">Provider</th><th scope="col">API key</th><th
            scope="col"
          >
            State
          </th><th scope="col">Expires</th><th scope="col">Updated</th>
        </tr>
      </thead><tbody>
        {#each resources.data?.items ?? [] as item (item.id)}<tr>
            <td data-label="ID"><code>{item.id}</code></td><td
              data-label="Kind"
            >
              {stateTitle(item.kind)}
            </td><td data-label="Route">{item.route}</td><td
              data-label="Provider"
            >
              {item.provider_name}<small>{item.upstream_model}</small>
            </td><td data-label="API key">
              {item.api_key_name}<small class="mono">{item.api_key_id}</small>
            </td><td data-label="State">
              <span class="badge">{stateTitle(item.state)}</span>
              {#if item.retained_settlement}<small>
                  Settlement {stateLabel(item.retained_settlement.state)}{item
                    .retained_settlement.missing_evidence
                    ? ' · usage evidence pending'
                    : ''}
                </small><button
                  class="button button-secondary button-sm"
                  type="button"
                  disabled={resources.isPlaceholderData}
                  onclick={() => {
                    selectedId = item.id;
                  }}
                >
                  Settlement controls
                </button>{/if}
              {#if item.settlement}
                <small>
                  Settlement {stateLabel(item.settlement.state)} ·
                  {item.settlement.settled_results}/{item.settlement
                    .expected_results ?? '—'} settled · {item.settlement
                    .uncertain_results} uncertain
                </small>
              {/if}
            </td><td data-label="Expires">
              {item.expires_at ? formatDate(item.expires_at) : '—'}
            </td><td data-label="Updated">{formatDate(item.updated_at)}</td>
          </tr>{/each}
      </tbody>
    </table>
  </ScrollTable>
  <CursorPagination
    {...cursorPaginationProps(
      paging,
      resources.isPlaceholderData ? null : resources.data?.nextCursor
    )}
    label="Provider resource pages"
  />
</QueryView>

<style>
  td small {
    display: block;
    color: var(--foreground-muted);
  }

  td code {
    overflow-wrap: anywhere;
    font-size: var(--text-caption);
  }
</style>
