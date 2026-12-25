<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import CapabilityEditor from './CapabilityEditor.svelte';
  import BulkPublishModelsDrawer from './BulkPublishModelsDrawer.svelte';
  import ModelInventoryTable from './ModelInventoryTable.svelte';
  import { overviewKeys } from '#lib/features/overview/api.js';
  import { providerKeys } from '#lib/domain/providers/api.js';

  import { resolve } from '$app/paths';
  import { useMutationIntent, usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { applyModelChange } from '../models/providerModelActions.js';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import { cursorPaginationProps, emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import { debouncedSearch } from '#lib/listing/search.svelte.js';
  import {
    getProvider,
    listProviderModelInventoryPage,
    type ProviderModelInventory
  } from '#lib/domain/providers/api.js';
  import { restoreFocusAfterUnmount } from '#lib/a11y/focusHandoff.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import type { components } from '#lib/management/schema.js';

  let editing = $state.raw<ProviderModelInventory>();
  let bulkOpen = $state(false);
  let selectedById = $state.raw<Record<string, ProviderModelInventory>>({});
  let bulkBarEl = $state<HTMLDivElement>();
  let searchInputEl = $state<HTMLInputElement>();
  let tableFieldsetEl = $state<HTMLFieldSetElement>();
  const capture = usePrincipalLifetime(() => {
    editing = undefined;
    bulkOpen = false;
    selectedById = {};
  });
  const activation = useMutationIntent();
  const surfaceLabels = {
    all: 'All surfaces',
    openai: 'OpenAI',
    anthropic: 'Anthropic',
    gemini: 'Gemini'
  } satisfies Partial<Record<components['schemas']['Surface'] | 'all', string>>;
  type SurfaceFilter = keyof typeof surfaceLabels;
  const eligibilityLabels = { all: 'Any eligibility', enabled: 'Enabled', disabled: 'Disabled' } as const;
  type EligibilityFilter = keyof typeof eligibilityLabels;
  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/providers'));
  const canPublish = $derived(access.allows('POST /api/v1/routes'));
  const selectedEntries = $derived(Object.values(selectedById));
  const selectedIds = $derived(new Set(Object.keys(selectedById)));
  const queryClient = useQueryClient();
  const pagination = $state(emptyCursorHistory());
  let search = $state('');
  let surface = $state<SurfaceFilter>('all');
  let eligibility = $state<EligibilityFilter>('all');
  const applied = $state<{ search: string; surface: SurfaceFilter; eligibility: EligibilityFilter }>({
    search: '',
    surface: 'all',
    eligibility: 'all'
  });

  function applyFilters() {
    if (applied.search === search && applied.surface === surface && applied.eligibility === eligibility) return;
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
    const enabled = applied.eligibility === 'all' ? undefined : applied.eligibility === 'enabled';
    const text = applied.search;
    const surfaceFilter = applied.surface === 'all' ? undefined : applied.surface;
    return {
      queryKey: providerKeys.filteredModelInventory(cursor, applied.search, applied.surface, applied.eligibility),
      queryFn: ({ signal }) => listProviderModelInventoryPage(cursor, enabled, signal, text, surfaceFilter),
      placeholderData: keepPreviousData
    };
  });
  const toggleAction = useAction();
  // Bumped whenever a toggle fails so the eligibility checkboxes are rebuilt
  // from stored state; the browser already flipped them optimistically, and a
  // one-way `checked` binding will not write back an unchanged value.
  let eligibilityVersion = $state(0);

  const inventory = $derived(models.data?.items ?? []);
  const filtering = $derived(Boolean(applied.search) || applied.surface !== 'all' || applied.eligibility !== 'all');
  function message(error: unknown) {
    return errorMessage(error, 'The model inventory could not be loaded.');
  }

  function isEligibleForBulkPublish(entry: ProviderModelInventory) {
    return entry.model.enabled && entry.available && entry.model.capabilities.length > 0;
  }

  function selectModel(entry: ProviderModelInventory, selected: boolean) {
    if (selected) {
      if (!isEligibleForBulkPublish(entry)) return;
      selectedById = { ...selectedById, [entry.model.id]: entry };
    } else if (entry.model.id in selectedById) {
      const next = { ...selectedById };
      delete next[entry.model.id];
      selectedById = next;
    }
  }

  function selectPageModels(entries: ProviderModelInventory[], selected: boolean) {
    const next = { ...selectedById };
    for (const entry of entries) {
      if (selected) {
        if (isEligibleForBulkPublish(entry)) next[entry.model.id] = entry;
      } else {
        delete next[entry.model.id];
      }
    }
    selectedById = next;
  }

  function clearSelection() {
    const origin = bulkBarEl;
    selectedById = {};
    void restoreFocusAfterUnmount(
      [() => tableFieldsetEl?.querySelector<HTMLInputElement>('input[data-select-all]'), () => searchInputEl],
      { origin, preventScroll: true }
    );
  }

  async function toggle(entry: ProviderModelInventory, enabled: boolean) {
    if (!canManage) return;
    const current = capture();
    await toggleAction.run(
      async () => {
        const provider = await getProvider(entry.provider_id);
        if (!current()) return;
        return applyModelChange(provider, entry.model.id, enabled, activation, current);
      },
      async (receipt) => {
        if (!receipt) return;
        if (!enabled && entry.model.id in selectedById) {
          selectModel(entry, false);
        }
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: providerKeys.summaries }),
          queryClient.invalidateQueries({ queryKey: providerKeys.modelCatalog }),
          queryClient.invalidateQueries({ queryKey: overviewKeys.root })
        ]);
        notify(receipt.notice);
      },
      {
        key: entry.model.id,
        failure: (error) => {
          eligibilityVersion += 1;
          void queryClient.invalidateQueries({ queryKey: providerKeys.modelCatalog });
          void queryClient.invalidateQueries({ queryKey: providerKeys.summaries });
          return message(error);
        }
      }
    );
  }
</script>

<FormErrorSummary message={toggleAction.error} />

<div class="filter-bar" role="search">
  <label class="form-field search">
    <span class="sr-only">Search models</span><input
      bind:this={searchInputEl}
      type="search"
      bind:value={search}
      oninput={() => {
        if (search === '') debounce.applyNow();
        else debounce.schedule();
      }}
      placeholder="Search models or providers"
    />
  </label>
  <SelectField label="Client surface" bind:value={surface} onchange={debounce.applyNow} options={surfaceLabels} />
  <SelectField
    label="Route eligibility"
    bind:value={eligibility}
    onchange={debounce.applyNow}
    options={eligibilityLabels}
  />
  {#if canManage}<a class="button button-primary" href={resolve('providers/new')}> Discover models </a>
  {/if}
</div>

{#if canPublish && selectedEntries.length > 0}
  <div class="bulk-action-bar" role="region" aria-label="Bulk route actions" bind:this={bulkBarEl}>
    <span class="bulk-count">
      {`${selectedEntries.length} ${selectedEntries.length === 1 ? 'model' : 'models'} selected`}
    </span>
    <div class="bulk-actions">
      <Button variant="quiet" small onclick={clearSelection} busy={false} disabled={toggleAction.busy}>
        Clear selection
      </Button>
      <Button variant="primary" small onclick={() => (bulkOpen = true)} busy={false} disabled={toggleAction.busy}>
        Publish routes
      </Button>
    </div>
  </div>
{/if}

<QueryView
  query={models}
  loading="Loading models…"
  failure={message(models.error)}
  updating={models.isPlaceholderData}
  emptyWhen={!inventory.length}
>
  {#snippet empty()}
    {#if !filtering}
      <EmptyState title="No models discovered">
        Connect a provider or refresh models on an existing provider to populate the model inventory.
        {#snippet action()}<a class="button button-secondary" href={resolve('providers')}> Open providers </a>{/snippet}
      </EmptyState>
    {:else}
      <EmptyState title="No matching models">
        No models match the active search or filter criteria.
        {#snippet action()}<Button onclick={clearFilters}>Clear filters</Button>{/snippet}
      </EmptyState>
    {/if}
  {/snippet}
  <fieldset disabled={toggleAction.busy} bind:this={tableFieldsetEl}>
    <ModelInventoryTable
      {inventory}
      {canManage}
      {canPublish}
      {selectedIds}
      busy={toggleAction.busy}
      updating={models.isPlaceholderData}
      {eligibilityVersion}
      onToggle={toggle}
      onEdit={(entry) => (editing = entry)}
      onSelect={selectModel}
      onSelectAll={selectPageModels}
    />
  </fieldset>
</QueryView>

{#if !models.isPending && !models.isError}<CursorPagination
    {...cursorPaginationProps(pagination, models.isPlaceholderData ? null : models.data?.nextCursor)}
    label="Model pages"
  />{/if}

{#if editing}
  <CapabilityEditor entry={editing} onClose={() => (editing = undefined)} />
{/if}

{#if bulkOpen && selectedEntries.length > 0}
  <BulkPublishModelsDrawer entries={selectedEntries} onClose={() => (bulkOpen = false)} onPublished={clearSelection} />
{/if}

<style>
  .search {
    flex: 1 1 16rem;
    max-width: 30rem;
  }
  .filter-bar > .button {
    margin-left: auto;
  }
  .bulk-action-bar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
    margin-bottom: 0.75rem;
    padding: 0.625rem 0.875rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface-subtle);
  }
  .bulk-count {
    font-size: var(--text-body-sm);
    font-weight: 500;
  }
  .bulk-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
  }
</style>
