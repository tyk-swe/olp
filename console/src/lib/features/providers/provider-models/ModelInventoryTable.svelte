<script lang="ts">
  import { resolve } from '$app/paths';
  import Button from '#lib/components/Button.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { formatInteger, stateLabel, stateTitle } from '#lib/format.js';
  import { metadataFacts } from '#lib/features/providers/provider-models/modelMetadata.js';
  import { lifecycleNotice } from '#lib/features/providers/provider-models/lifecycle.js';
  import { formatReferencePrice } from '#lib/features/providers/provider-models/referencePrice.js';
  import type { ProviderModelInventory } from '#lib/domain/providers/api.js';

  let {
    inventory,
    canManage,
    canPublish = false,
    showProvider = true,
    selectedIds = new Set<string>(),
    busy,
    updating,
    eligibilityVersion,
    onEdit,
    onToggle,
    onSelect,
    onSelectAll
  }: {
    inventory: ProviderModelInventory[];
    canManage: boolean;
    canPublish?: boolean;
    showProvider?: boolean;
    selectedIds?: ReadonlySet<string>;
    busy: boolean;
    updating: boolean;
    eligibilityVersion: number;
    onEdit: (entry: ProviderModelInventory) => void;
    onToggle: (entry: ProviderModelInventory, enabled: boolean) => void;
    onSelect?: (entry: ProviderModelInventory, selected: boolean) => void;
    onSelectAll?: (entries: ProviderModelInventory[], selected: boolean) => void;
  } = $props();

  const canSelect = $derived(canManage || canPublish);
  const isEligible = (entry: ProviderModelInventory) =>
    entry.model.enabled && entry.available && entry.model.capabilities.length > 0;
  const isSelectable = (entry: ProviderModelInventory) => canManage || isEligible(entry);

  const selectableEntries = $derived(inventory.filter(isSelectable));
  const selectedCount = $derived(selectableEntries.filter((entry) => selectedIds.has(entry.model.id)).length);
  const allSelected = $derived(selectableEntries.length > 0 && selectedCount === selectableEntries.length);
  const someSelected = $derived(selectedCount > 0 && selectedCount < selectableEntries.length);
</script>

{#snippet selectionHeader()}
  <input
    type="checkbox"
    data-select-all
    aria-label={canManage ? 'Select all models on this page' : 'Select all eligible models on this page'}
    checked={allSelected}
    indeterminate={someSelected}
    disabled={busy || updating || selectableEntries.length === 0}
    onchange={(event) => onSelectAll?.(selectableEntries, event.currentTarget.checked)}
  />
{/snippet}

<QueryTable
  emptyText="Sync the provider to discover its available models."
  rows={inventory}
  key={(entry) => `${entry.provider_id}-${entry.model.id}`}
  label="Provider models"
  busy={updating}
  tableClass={showProvider ? 'model-inventory-table' : 'model-inventory-table scoped-provider-table'}
  columns={[
    ...(canSelect ? [{ label: 'Select', class: 'select-col', header: selectionHeader }] : []),
    { label: 'Model', class: 'model-col' },
    ...(showProvider ? [{ label: 'Provider', class: 'provider-col' }] : []),
    { label: 'Context', class: 'num-col' },
    { label: 'Max output', class: 'num-col' },
    { label: 'Price (in / out / 1M)', class: 'price-cell' },
    { label: 'Capabilities and source', class: 'capabilities-col' },
    { label: 'Route eligibility', class: 'eligibility-col' },
    { label: 'Route', class: 'route-col' }
  ]}
>
  {#snippet row(entry)}
    {@const facts = metadataFacts(entry.metadata)}
    {@const lifecycle = lifecycleNotice(entry.lifecycle)}
    {@const price = formatReferencePrice(entry.reference_price)}
    {@const selectable = isSelectable(entry)}
    {#if canSelect}
      <td class="select-col">
        <input
          type="checkbox"
          aria-label={canManage
            ? `Select ${entry.model.upstream_model}`
            : `Select ${entry.model.upstream_model} for bulk route publishing`}
          checked={selectable && selectedIds.has(entry.model.id)}
          disabled={busy || updating || !selectable}
          onchange={(event) => onSelect?.(entry, event.currentTarget.checked)}
        />
      </td>
    {/if}
    <td class="model-col">
      <strong>{entry.model.display_name}</strong><br /><code>
        {entry.model.upstream_model}
      </code>{#if lifecycle}<small class="lifecycle-notice" class:danger={lifecycle.tone === 'danger'}>
          {lifecycle.text}
        </small>{/if}{#if facts.length}<details class="model-facts">
          <summary>Upstream metadata</summary>
          <dl>
            {#each facts as fact (fact.label)}<div>
                <dt>{fact.label}</dt>
                <dd>{fact.value}</dd>
              </div>{/each}
          </dl>
        </details>
      {/if}
    </td>
    {#if showProvider}
      <td class="provider-col">
        <a class="table-link" href={resolve(`providers/${entry.provider_id}`)}>
          {entry.provider_name}
        </a>
        <br />
        <StatusBadge label={stateLabel(entry.provider_kind)} />
      </td>
    {/if}
    <td class="num-col">{formatInteger(entry.metadata.context_length)}</td>
    <td class="num-col">{formatInteger(entry.metadata.max_output_tokens)}</td>
    <td class="price-cell">
      {#if price.listed}
        <a
          class="table-link price-rates"
          href={resolve('pricing/sources')}
          aria-label={`${price.summary} reference price for ${entry.model.display_name}`}
        >
          {price.summary}
        </a>
        {#if price.cached}
          <small class="price-cached">{price.cached}</small>
        {/if}
      {:else}
        <a
          class="table-link price-unlisted"
          href={resolve('pricing/rate-cards')}
          aria-label={`${price.summary}, configure rate card for ${entry.model.display_name}`}
        >
          {price.summary}
        </a>
      {/if}
    </td>
    <td class="capabilities-col">
      <div class="capabilities">
        {#each entry.model.capabilities as capability (`${capability.operation}-${capability.surface}-${capability.mode}`)}
          <StatusBadge tone={capability.source === 'certified' ? 'success' : 'neutral'}>
            <strong>{stateTitle(capability.operation)}</strong>
            {stateLabel(capability.surface)} · {stateLabel(capability.mode)} ·
            {stateLabel(capability.source)}
          </StatusBadge>
        {/each}
      </div>
      {#if canManage}
        <Button
          busy={false}
          small
          variant="quiet"
          disabled={busy || updating}
          srContext={`for ${entry.model.display_name}`}
          onclick={() => onEdit(entry)}
        >
          Edit capabilities
        </Button>
      {/if}
    </td>
    <td class="eligibility-col">
      <label class="check-field">
        {#key `${entry.model.id}:${eligibilityVersion}`}<input
            type="checkbox"
            checked={entry.model.enabled}
            disabled={!canManage || busy || updating}
            onchange={(event) => onToggle(entry, event.currentTarget.checked)}
          />{/key}<span>
          {entry.model.enabled ? 'Enabled' : 'Disabled'}
          <span class="sr-only">for {entry.model.display_name}</span>
        </span>
      </label>
    </td>
    <td class="route-col">
      {#if entry.model.enabled && entry.available}
        <a class="table-link" href={`${resolve('routes/new')}?model=${encodeURIComponent(entry.model.id)}`}>
          Create route <span class="sr-only">for {entry.model.display_name}</span>
        </a>
      {/if}
    </td>
  {/snippet}
</QueryTable>

<style>
  :global(.data-table.model-inventory-table) {
    width: 100%;
    min-width: 56rem;
  }
  :global(.data-table.model-inventory-table :is(th, td)) {
    padding-inline: 0.625rem;
  }
  :global(.data-table.model-inventory-table thead th) {
    height: auto;
    line-height: 1.25;
    white-space: normal;
  }
  :global(.data-table.model-inventory-table.scoped-provider-table) {
    min-width: 60rem;
  }
  :global(.data-table.model-inventory-table .select-col) {
    width: 2.25rem;
    text-align: center;
  }
  :global(.data-table.model-inventory-table .model-col) {
    min-width: 10.5rem;
  }
  :global(.data-table.model-inventory-table .provider-col) {
    min-width: 7.5rem;
  }
  :global(.data-table.model-inventory-table td.num-col) {
    white-space: nowrap;
  }
  :global(.data-table.model-inventory-table .capabilities-col) {
    min-width: 11rem;
  }
  :global(.data-table.model-inventory-table td.eligibility-col),
  :global(.data-table.model-inventory-table td.route-col) {
    white-space: nowrap;
  }
  .eligibility-col .check-field,
  .route-col .table-link {
    white-space: nowrap;
  }
  .price-cell {
    white-space: nowrap;
    font-variant-numeric: tabular-nums;
  }
  .price-rates {
    display: block;
  }
  .price-cached {
    display: block;
    margin-top: 0.15rem;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .price-unlisted {
    color: var(--foreground-muted);
  }
  code {
    font-size: var(--text-caption);
  }
  .model-facts {
    max-width: 22rem;
    margin-top: 0.4rem;
  }
  .model-facts summary {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .model-facts dl {
    display: grid;
    gap: 0.3rem;
    margin-top: 0.5rem;
    font-size: var(--text-caption);
  }
  .model-facts div {
    display: grid;
    grid-template-columns: minmax(0, 9rem) minmax(0, 1fr);
    gap: 0.5rem;
  }
  .model-facts dt {
    color: var(--foreground-muted);
  }
  .model-facts dd {
    overflow-wrap: anywhere;
  }
  .capabilities {
    display: flex;
    max-width: 38rem;
    flex-wrap: wrap;
    gap: 0.35rem;
  }
  .capabilities :global(.badge) {
    max-width: 100%;
    flex-wrap: wrap;
    gap: 0.25rem;
    white-space: normal;
  }
  .capabilities + :global(.button) {
    margin-top: 0.35rem;
    white-space: nowrap;
  }
  .lifecycle-notice {
    display: block;
    margin-top: 0.3rem;
    color: var(--warning);
    font-size: var(--text-caption);
  }
  .lifecycle-notice.danger {
    color: var(--danger);
  }
  @media (max-width: 40rem) {
    :global(.data-table.model-inventory-table .model-col:first-child) {
      min-width: 0;
    }
  }
</style>
