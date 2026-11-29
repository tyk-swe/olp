<script lang="ts">
  import FormField from '#lib/components/FormField.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import { stateTitle } from '#lib/format.js';
  import PriceFields from './PriceFields.svelte';
  import { operationKinds } from './history/api';
  import { emptyPriceRow } from './priceEntry.js';
  import type {
    RateCardRevisionDraft,
    RateCardRevisionField
  } from './rateCardDraft';
  import type {
    ProviderKindCapability,
    ProviderVendor
  } from '#lib/domain/providers/api.js';

  let {
    draft = $bindable(),
    canEdit,
    busy,
    error,
    fieldErrors,
    kinds,
    vendors,
    onRemovePrice,
    onSubmit
  }: {
    draft: RateCardRevisionDraft;
    canEdit: boolean;
    busy: boolean;
    error: string;
    fieldErrors: FieldErrors<RateCardRevisionField>;
    kinds: ProviderKindCapability[];
    vendors: ProviderVendor[];
    onRemovePrice: () => void;
    onSubmit: (event: SubmitEvent & { currentTarget: HTMLFormElement }) => void;
  } = $props();
</script>

<form class="revision-form" novalidate onsubmit={onSubmit}>
  <div class="form-grid">
    <FormField label="Markup" error={fieldErrors.markup}>
      {#snippet control(attributes)}
        <input
          {...attributes}
          bind:value={draft.markup}
          inputmode="decimal"
          placeholder="1.25"
          required
          disabled={!canEdit}
        />
      {/snippet}
    </FormField>
    <FormField label="Effective at" error={fieldErrors.effectiveAt}>
      {#snippet control(attributes)}
        <input
          {...attributes}
          aria-describedby={[
            attributes['aria-describedby'],
            'card-effective-help'
          ]
            .filter(Boolean)
            .join(' ')}
          bind:value={draft.effectiveAt}
          type="datetime-local"
          disabled={!canEdit}
        /><small id="card-effective-help">
          Leave blank to apply immediately.
        </small>
      {/snippet}
    </FormField>
  </div>
  {#each draft.rows as row, index (index)}
    <fieldset class="explicit-price">
      <legend>Explicit price {index + 1}</legend>
      <div class="form-grid">
        <div class="form-field">
          <label for={`card-kind-${index}`}>Provider kind</label><select
            id={`card-kind-${index}`}
            bind:value={row.providerKind}
            disabled={!canEdit}
          >
            {#each kinds as option (option.kind)}<option value={option.kind}>
                {option.label}
              </option>{/each}
          </select>
        </div>
        <div class="form-field">
          <label for={`card-vendor-${index}`}>Vendor scope</label><select
            id={`card-vendor-${index}`}
            bind:value={row.vendorId}
            disabled={!canEdit}
          >
            <option value="">
              All vendors
            </option>{#each vendors.filter((vendor) => vendor.connector === row.providerKind) as vendor (vendor.id)}<option
                value={vendor.id}
              >
                {vendor.name}
              </option>{/each}
          </select>
        </div>
        <FormField label="Model" error={fieldErrors[`model-${index}`]}>
          {#snippet control(attributes)}
            <input
              {...attributes}
              bind:value={row.model}
              required
              disabled={!canEdit}
            />
          {/snippet}
        </FormField>
        <div class="form-field">
          <label for={`card-operation-${index}`}>Operation</label><select
            id={`card-operation-${index}`}
            bind:value={row.operation}
            disabled={!canEdit}
          >
            {#each operationKinds as option (option)}<option value={option}>
                {stateTitle(option)}
              </option>{/each}
          </select>
        </div>
        <PriceFields
          idPrefix={`card-${index}`}
          {canEdit}
          bind:inputPrice={row.inputPrice}
          bind:cachedInputPrice={row.cachedInputPrice}
          bind:cacheWritePrice={row.cacheWritePrice}
          bind:cacheWrite5mPrice={row.cacheWrite5mPrice}
          bind:cacheWrite1hPrice={row.cacheWrite1hPrice}
          bind:outputPrice={row.outputPrice}
          bind:unitPrice={row.unitPrice}
          bind:audioInputPrice={row.audioInputPrice}
          bind:cachedAudioInputPrice={row.cachedAudioInputPrice}
          bind:audioOutputPrice={row.audioOutputPrice}
          bind:imageInputPrice={row.imageInputPrice}
          bind:cachedImageInputPrice={row.cachedImageInputPrice}
          bind:imageOutputPrice={row.imageOutputPrice}
          bind:perRequestPrice={row.perRequestPrice}
          bind:trainingPrice={row.trainingPrice}
          bind:storagePrice={row.storagePrice}
          bind:cacheStoragePrice={row.cacheStoragePrice}
          bind:containerFees={row.containerFees}
          bind:batchMultiplier={row.batchMultiplier}
          bind:toolFees={row.toolFees}
          bind:tiers={row.tiers}
          bind:windowZone={row.windowZone}
          bind:windowPeriods={row.windowPeriods}
        />
      </div>
      <button
        type="button"
        class="button button-quiet button-sm"
        disabled={!canEdit}
        onclick={() => {
          draft.rows = draft.rows.filter((_, i) => i !== index);
          onRemovePrice();
        }}
      >
        Remove price
      </button>
    </fieldset>
  {/each}
  <button
    type="button"
    class="button button-secondary button-sm add"
    disabled={!canEdit}
    onclick={() => {
      draft.rows = [...draft.rows, emptyPriceRow(kinds[0]?.kind ?? '')];
    }}
  >
    Add explicit price
  </button>
  {#if error}<p
      class="inline-problem"
      role="alert"
      tabindex="-1"
      data-error-summary
    >
      {error}
    </p>{/if}
  <div class="form-actions">
    <button
      class="button button-primary"
      type="submit"
      disabled={!canEdit || busy}
    >
      {busy ? 'Publishing…' : 'Publish revision'}
    </button>
  </div>
</form>

<style>
  .revision-form {
    display: grid;
    gap: var(--space);
    padding-block: 0.5rem;
  }
  .explicit-price {
    min-width: 0;
    margin: 0;
    padding: 0;
    border: 0;
  }
  legend {
    margin-bottom: 0.75rem;
    padding: 0;
    font-weight: 600;
  }
  .explicit-price > .button {
    margin-top: 0.75rem;
  }
  .add {
    justify-self: start;
  }
</style>
