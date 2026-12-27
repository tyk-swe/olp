<script lang="ts">
  import { untrack, type Snippet } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import FilterStatus from '#lib/components/FilterStatus.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import CapabilityEditor from './CapabilityEditor.svelte';
  import BulkPublishModelsDrawer from './BulkPublishModelsDrawer.svelte';
  import ModelInventoryTable from './ModelInventoryTable.svelte';
  import { overviewKeys } from '#lib/features/overview/api.js';
  import {
    getProvider,
    listProviderModelInventoryPage,
    providerKeys,
    type ProviderModelInventory
  } from '#lib/domain/providers/api.js';
  import { useMutationIntent, usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { applyBatchModelChange, applyModelChange } from '../models/providerModelActions.js';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import { cursorPaginationProps, emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import { debouncedSearch } from '#lib/listing/search.svelte.js';
  import { restoreFocusAfterUnmount } from '#lib/a11y/focusHandoff.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import type { components } from '#lib/management/schema.js';

  export type ProviderFilterOption = { value: string; label: string };

  let {
    fixedProviderId,
    providerId = '',
    providerOptions = [],
    onProviderChange,
    externalBusy = false,
    externalError = '',
    emptyTitle = 'No models discovered',
    emptyDescription = 'Connect a provider or refresh models on an existing provider to populate the model inventory.',
    emptyAction,
    actions,
    onMutated
  }: {
    fixedProviderId?: string;
    providerId?: string;
    providerOptions?: readonly ProviderFilterOption[];
    onProviderChange?: (providerId: string) => void;
    externalBusy?: boolean;
    externalError?: string;
    emptyTitle?: string;
    emptyDescription?: string;
    emptyAction?: Snippet;
    actions?: Snippet;
    onMutated?: () => Promise<void> | void;
  } = $props();

  let editing = $state.raw<ProviderModelInventory>();
  let bulkOpen = $state(false);
  let selectedById = $state.raw<Record<string, ProviderModelInventory>>({});
  let bulkBarEl = $state<HTMLDivElement>();
  let errorRegionEl = $state<HTMLDivElement>();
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
  const canSelect = $derived(canManage || canPublish);
  const selectedEntries = $derived(Object.values(selectedById));
  const selectedIds = $derived(new Set(Object.keys(selectedById)));
  const disabledSelected = $derived(selectedEntries.filter((entry) => !entry.model.enabled));
  const enabledSelected = $derived(selectedEntries.filter((entry) => entry.model.enabled));
  const publishableSelected = $derived(selectedEntries.filter(isEligibleForBulkPublish));
  const queryClient = useQueryClient();
  const pagination = $state(emptyCursorHistory());
  let search = $state('');
  let surface = $state<SurfaceFilter>('all');
  let eligibility = $state<EligibilityFilter>('all');
  let selectedProvider = $derived(providerId);
  const applied = $state<{ search: string; surface: SurfaceFilter; eligibility: EligibilityFilter }>({
    search: '',
    surface: 'all',
    eligibility: 'all'
  });

  const activeProviderId = $derived(fixedProviderId ?? providerId);

  let lastProviderId = untrack(() => activeProviderId);
  $effect(() => {
    const nextProvider = activeProviderId;
    if (nextProvider !== lastProviderId) {
      lastProviderId = nextProvider;
      resetCursor(pagination);
    }
  });

  let lastFixedProvider = untrack(() => fixedProviderId);
  $effect(() => {
    if (fixedProviderId !== lastFixedProvider) {
      lastFixedProvider = fixedProviderId;
      editing = undefined;
      bulkOpen = false;
      selectedById = {};
    }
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
    if (!fixedProviderId && providerId) {
      selectedProvider = '';
      onProviderChange?.('');
    }
    debounce.applyNow();
  }

  const models = createQuery(() => {
    const cursor = pagination.cursor;
    const enabled = applied.eligibility === 'all' ? undefined : applied.eligibility === 'enabled';
    const text = applied.search;
    const surfaceFilter = applied.surface === 'all' ? undefined : applied.surface;
    const scopedProvider = activeProviderId || undefined;
    return {
      queryKey: providerKeys.filteredModelInventory(
        cursor,
        applied.search,
        applied.surface,
        applied.eligibility,
        activeProviderId
      ),
      queryFn: ({ signal }) =>
        listProviderModelInventoryPage(cursor, enabled, signal, text, surfaceFilter, scopedProvider),
      placeholderData: keepPreviousData
    };
  });
  const toggleAction = useAction();
  const busy = $derived(toggleAction.busy || externalBusy);
  const errorSummary = $derived(toggleAction.error || externalError);

  // Bumped whenever a toggle fails so the eligibility checkboxes are rebuilt
  // from stored state; the browser already flipped them optimistically, and a
  // one-way `checked` binding will not write back an unchanged value.
  let eligibilityVersion = $state(0);

  const inventory = $derived(models.data?.items ?? []);
  // Refresh selected rows without dropping other pages or changing an open publish draft.
  $effect(() => {
    if (bulkOpen || models.isFetching || models.isPlaceholderData || models.isError) return;
    const rows = inventory;
    untrack(() => {
      const refreshed = rows.filter((entry) => entry.model.id in selectedById);
      if (refreshed.length) selectPageModels(refreshed, true);
    });
  });

  const filtering = $derived(
    Boolean(applied.search) ||
      applied.surface !== 'all' ||
      applied.eligibility !== 'all' ||
      (!fixedProviderId && Boolean(activeProviderId))
  );
  function message(error: unknown) {
    return errorMessage(error, 'The model inventory could not be loaded.');
  }

  function isEligibleForBulkPublish(entry: ProviderModelInventory) {
    return entry.model.enabled && entry.available && entry.model.capabilities.length > 0;
  }

  function selectModel(entry: ProviderModelInventory, selected: boolean) {
    if (selected) {
      if (!canManage && !isEligibleForBulkPublish(entry)) return;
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
      if (selected && (canManage || isEligibleForBulkPublish(entry))) {
        next[entry.model.id] = entry;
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
        if (entry.model.id in selectedById) {
          selectedById = { ...selectedById, [entry.model.id]: { ...entry, model: { ...entry.model, enabled } } };
        }
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: providerKeys.summaries }),
          queryClient.invalidateQueries({ queryKey: providerKeys.modelCatalog }),
          queryClient.invalidateQueries({ queryKey: overviewKeys.root }),
          onMutated?.()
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

  async function bulkToggle(enabled: boolean) {
    if (!canManage) return;
    const targets = enabled ? disabledSelected : enabledSelected;
    if (targets.length === 0) return;
    const current = capture();
    const actionKey = enabled ? 'bulk-enable' : 'bulk-disable';
    let shouldClearSelection = false;
    const completed = await toggleAction.run(
      () => applyBatchModelChange(targets, enabled, activation, current),
      async (result) => {
        if (!result) return;
        if (result.updatedModelIds.length > 0) {
          if (result.updatedModelIds.length === targets.length) {
            if (result.error) {
              selectedById = {};
            } else {
              shouldClearSelection = true;
            }
          } else {
            const next = { ...selectedById };
            for (const id of result.updatedModelIds) {
              delete next[id];
            }
            selectedById = next;
          }
          await Promise.all([
            queryClient.invalidateQueries({ queryKey: providerKeys.summaries }),
            queryClient.invalidateQueries({ queryKey: providerKeys.modelCatalog }),
            queryClient.invalidateQueries({ queryKey: overviewKeys.root }),
            onMutated?.()
          ]);
          if (result.notice) notify(result.notice);
        }
        if (result.error) {
          eligibilityVersion += 1;
          if (result.updatedModelIds.length === 0) {
            await Promise.all([
              queryClient.invalidateQueries({ queryKey: providerKeys.summaries }),
              queryClient.invalidateQueries({ queryKey: providerKeys.modelCatalog })
            ]);
          }
          throw new Error(result.error);
        }
      },
      { key: actionKey, failure: (error) => message(error) }
    );
    if (!current()) return;
    if (completed && shouldClearSelection) {
      clearSelection();
    } else if (!completed && toggleAction.error) {
      await focusFormError(errorRegionEl);
    }
  }
</script>

<div bind:this={errorRegionEl}>
  <FormErrorSummary message={errorSummary} />
</div>

<div class="filter-bar" role="search">
  <InputField
    inline
    class="search"
    bind:inputEl={searchInputEl}
    label="Search models"
    type="search"
    bind:value={search}
    oninput={() => {
      if (search === '') debounce.applyNow();
      else debounce.schedule();
    }}
    placeholder={fixedProviderId ? 'Search models' : 'Search models or providers'}
  />
  {#if !fixedProviderId}
    <SelectField
      label="Provider"
      bind:value={selectedProvider}
      onchange={() => {
        onProviderChange?.(selectedProvider);
      }}
      options={providerOptions}
    />
  {/if}
  <SelectField label="Client surface" bind:value={surface} onchange={debounce.applyNow} options={surfaceLabels} />
  <SelectField
    label="Route eligibility"
    bind:value={eligibility}
    onchange={debounce.applyNow}
    options={eligibilityLabels}
  />
  {#if actions}
    <div class="filter-actions">
      {@render actions()}
    </div>
  {/if}
</div>

<FilterStatus
  count={inventory.length}
  {filtering}
  filterKey={`${applied.search}:${applied.surface}:${applied.eligibility}:${activeProviderId}:${pagination.cursor ?? ''}`}
  itemLabel={['model', 'models']}
  paginated={Boolean(models.data?.nextCursor || pagination.cursor || pagination.history.length)}
  emptyMessage={filtering ? 'No matching models' : emptyTitle}
  pending={search !== applied.search ||
    models.isPending ||
    models.isError ||
    models.isFetching ||
    models.isPlaceholderData}
  debounceMs={0}
/>

{#if canSelect && selectedEntries.length > 0}
  <div class="bulk-action-bar" role="region" aria-label="Bulk model actions" bind:this={bulkBarEl}>
    <span class="bulk-count">
      {`${selectedEntries.length} ${selectedEntries.length === 1 ? 'model' : 'models'} selected`}
    </span>
    <div class="bulk-actions">
      <Button variant="quiet" small onclick={clearSelection} busy={false} disabled={busy}>Clear selection</Button>
      {#if canManage}
        <Button
          variant="secondary"
          small
          onclick={() => bulkToggle(true)}
          busy={toggleAction.busy && toggleAction.key === 'bulk-enable'}
          disabled={(busy && toggleAction.key !== 'bulk-enable') || disabledSelected.length === 0}
        >
          Enable selected
        </Button>
        <Button
          variant="secondary"
          small
          onclick={() => bulkToggle(false)}
          busy={toggleAction.busy && toggleAction.key === 'bulk-disable'}
          disabled={(busy && toggleAction.key !== 'bulk-disable') || enabledSelected.length === 0}
        >
          Disable selected
        </Button>
      {/if}
      {#if canPublish}
        <Button
          variant="primary"
          small
          onclick={() => (bulkOpen = true)}
          busy={false}
          disabled={busy || publishableSelected.length === 0}
        >
          Publish routes
        </Button>
      {/if}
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
      <EmptyState title={emptyTitle}>
        {emptyDescription}
        {#snippet action()}
          {#if emptyAction}{@render emptyAction()}{/if}
        {/snippet}
      </EmptyState>
    {:else}
      <EmptyState title="No matching models">
        No models match the active search or filter criteria.
        {#snippet action()}<Button busy={false} onclick={clearFilters}>Clear filters</Button>{/snippet}
      </EmptyState>
    {/if}
  {/snippet}
  <fieldset disabled={busy} bind:this={tableFieldsetEl}>
    <ModelInventoryTable
      {inventory}
      {canManage}
      {canPublish}
      showProvider={!fixedProviderId}
      {selectedIds}
      {busy}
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
  <CapabilityEditor entry={editing} onClose={() => (editing = undefined)} onSaved={onMutated} />
{/if}

{#if bulkOpen && publishableSelected.length > 0}
  <BulkPublishModelsDrawer
    entries={publishableSelected}
    onClose={() => (bulkOpen = false)}
    onPublished={clearSelection}
  />
{/if}

<style>
  .filter-bar :global(.search) {
    flex: 1 1 16rem;
    max-width: 30rem;
  }
  .filter-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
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
