<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ModelInventoryTable from './ModelInventoryTable.svelte';
  import { overviewKeys } from '#lib/features/overview/index.js';
  import { providerKeys } from '#lib/domain/providers/providerKeys.js';

  import { resolve } from '$app/paths';
  import type { Component } from 'svelte';
  import {
    createQuery,
    keepPreviousData,
    useQueryClient
  } from '@tanstack/svelte-query';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import {
    cursorPaginationProps,
    emptyCursorHistory,
    resetCursor
  } from '#lib/listing/pagination.js';
  import { debouncedSearch } from '#lib/listing/search.svelte.js';
  import { getProvider } from '#lib/domain/providers/api.js';
  import {
    listProviderModelInventoryPage,
    setProviderModel,
    type ProviderModelInventory
  } from '#lib/features/providers/models.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import type { components } from '#lib/management/schema.js';

  let {
    BulkRoutes
  }: {
    BulkRoutes: Component<{
      models: ProviderModelInventory[];
      canManage: boolean;
      outdated: boolean;
    }>;
  } = $props();
  const surfaceLabels: Partial<
    Record<components['schemas']['Surface'] | 'all', string>
  > = {
    all: 'All surfaces',
    openai: 'OpenAI',
    anthropic: 'Anthropic',
    gemini: 'Gemini'
  };
  const access = useRole();
  const canManage = $derived(access.can('providers.manage'));
  const queryClient = useQueryClient();
  const pagination = $state(emptyCursorHistory());
  let search = $state('');
  let surface = $state('all');
  let eligibility = $state('all');
  /// The filters the current page request reflects. They move together with
  /// the cursor reset so a request never pairs a new filter with an old page.
  const applied = $state({ search: '', surface: 'all', eligibility: 'all' });

  function applyFilters() {
    if (
      applied.search === search &&
      applied.surface === surface &&
      applied.eligibility === eligibility
    )
      return;
    applied.search = search;
    applied.surface = surface;
    applied.eligibility = eligibility;
    resetCursor(pagination);
  }
  const debounce = debouncedSearch(applyFilters);

  function clearFilters() {
    search = '';
    surface = 'all';
    eligibility = 'all';
    debounce.applyNow();
  }

  const models = createQuery(() => {
    const cursor = pagination.cursor;
    const enabled =
      applied.eligibility === 'all'
        ? undefined
        : applied.eligibility === 'enabled';
    const text = applied.search;
    const surfaceFilter =
      applied.surface === 'all'
        ? undefined
        : (applied.surface as 'openai' | 'anthropic' | 'gemini');
    return {
      queryKey: providerKeys.filteredModelInventory(
        cursor,
        applied.search,
        applied.surface,
        applied.eligibility
      ),
      queryFn: ({ signal }) =>
        listProviderModelInventoryPage(
          cursor,
          enabled,
          signal,
          text,
          surfaceFilter
        ),
      placeholderData: keepPreviousData
    };
  });
  const toggleAction = useAction();
  // Bumped whenever a toggle fails so the eligibility checkboxes are rebuilt
  // from stored state; the browser already flipped them optimistically, and a
  // one-way `checked` binding will not write back an unchanged value.
  let eligibilityVersion = $state(0);
  let notice = $state('');

  const inventory = $derived(models.data?.items ?? []);
  const filtering = $derived(
    Boolean(applied.search) ||
      applied.surface !== 'all' ||
      applied.eligibility !== 'all'
  );
  const enabledCount = $derived(
    inventory.filter(({ model }) => model.enabled).length
  );
  const capabilityCount = $derived(
    inventory.reduce((count, { model }) => count + model.capabilities.length, 0)
  );
  const providerCount = $derived(
    new Set(inventory.map((entry) => entry.provider_id)).size
  );

  function message(error: unknown) {
    return errorMessage(error, 'The model inventory could not be loaded.');
  }

  async function toggle(entry: ProviderModelInventory, enabled: boolean) {
    if (!canManage) return;
    notice = '';
    await toggleAction.run(
      async () => {
        const provider = await getProvider(entry.provider_id);
        const capabilities = entry.model.capabilities.map(
          ({ operation, surface, mode }) => ({ operation, surface, mode })
        );
        return setProviderModel(
          provider,
          entry.model.id,
          enabled,
          capabilities
        );
      },
      async () => {
        await Promise.all([
          queryClient.invalidateQueries({
            queryKey: providerKeys.summaries
          }),
          queryClient.invalidateQueries({
            queryKey: providerKeys.modelCatalog
          }),
          queryClient.invalidateQueries({ queryKey: overviewKeys.root })
        ]);
        notice = `Model eligibility staged. Activate ${entry.provider_name} to apply the change.`;
      },
      {
        key: entry.model.id,
        failure: (error) => {
          eligibilityVersion += 1;
          void queryClient.invalidateQueries({
            queryKey: providerKeys.modelCatalog
          });
          return message(error);
        }
      }
    );
  }
</script>

<PageTitle title="Models" />

{#if !canManage}<ReadOnlyNote>
    Your role can view the model inventory but not change route eligibility.
  </ReadOnlyNote>{/if}

<div class="metric-grid">
  <article class="card metric-card">
    <p>Models on page</p>
    <strong>{inventory.length}</strong>
  </article>
  <article class="card metric-card">
    <p>Route eligible on page</p>
    <strong>{enabledCount}</strong>
  </article>
  <article class="card metric-card">
    <p>Capabilities on page</p>
    <strong>{capabilityCount}</strong>
  </article>
  <article class="card metric-card">
    <p>Providers on page</p>
    <strong>{providerCount}</strong>
  </article>
</div>

{#if toggleAction.error}
  <Callout tone="danger">{toggleAction.error}</Callout>
{/if}

{#if notice}<Callout tone="success">{notice}</Callout>{/if}

<div class="filter-bar" role="search">
  <label class="form-field search">
    <span class="sr-only">Search models</span><input
      type="search"
      bind:value={search}
      oninput={() => {
        if (search === '') debounce.applyNow();
        else debounce.schedule();
      }}
      placeholder="Search models or providers"
    />
  </label>
  <label class="form-field">
    <span>Client surface</span><select
      bind:value={surface}
      onchange={debounce.applyNow}
    >
      {#each Object.entries(surfaceLabels) as [value, label] (value)}
        <option {value}>{label}</option>
      {/each}
    </select>
  </label>
  <label class="form-field">
    <span>Route eligibility</span><select
      bind:value={eligibility}
      onchange={debounce.applyNow}
    >
      <option value="all">Any eligibility</option><option value="enabled">
        Enabled
      </option><option value="disabled">Disabled</option>
    </select>
  </label>
  {#if canManage}<a
      class="button button-primary"
      href={resolve('providers/new')}
    >
      Discover models
    </a>
  {/if}
</div>

<BulkRoutes
  models={inventory}
  {canManage}
  outdated={models.isPlaceholderData}
/>

<QueryView
  query={models}
  loading="Loading certified models…"
  failure={message(models.error)}
  updating={models.isPlaceholderData}
  emptyWhen={!inventory.length}
>
  {#snippet empty()}
    {#if !filtering}
      <EmptyState title="No models discovered">
        Run a provider probe and capability review first.
        {#snippet action()}<a
            class="button button-secondary"
            href={resolve('providers')}
          >
            Open providers
          </a>{/snippet}
      </EmptyState>
    {:else}
      <EmptyState title="No matching models">
        Clear the filters, or use the pagination below to search another page.
        {#snippet action()}<button
            class="button button-secondary"
            type="button"
            onclick={clearFilters}
          >
            Clear filters
          </button>{/snippet}
      </EmptyState>
    {/if}
  {/snippet}
  <ModelInventoryTable
    {inventory}
    {canManage}
    busy={toggleAction.busy}
    updating={models.isPlaceholderData}
    {eligibilityVersion}
    onToggle={toggle}
  />
</QueryView>

{#if !models.isPending && !models.isError}<CursorPagination
    {...cursorPaginationProps(
      pagination,
      models.isPlaceholderData ? null : models.data?.nextCursor
    )}
    label="Model pages"
  />{/if}

<div class="policy">
  <Callout title="Unsupported operations are rejected">
    Cross-protocol routes reject what a target cannot represent faithfully, and
    unknown source fields do not count as certified support.
  </Callout>
</div>

<style>
  .search {
    flex: 1 1 16rem;
    max-width: 30rem;
  }
  .filter-bar > .button {
    margin-left: auto;
  }
  .policy {
    margin-top: var(--space);
  }
</style>
