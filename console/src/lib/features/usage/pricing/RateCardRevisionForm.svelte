<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import { stateTitle } from '#lib/format.js';
  import PriceFields from './PriceFields.svelte';
  import { OPERATION_KINDS } from '#lib/management/enums.js';
  import { emptyPriceRow } from './rateCardDraft.js';
  import type { RateCardRevisionDraft, RateCardRevisionField } from './rateCardDraft.js';
  import type { ProviderKindCapability, ProviderVendor } from '#lib/domain/providers/api.js';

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

  const operationOptions = OPERATION_KINDS.map((value) => ({ value, label: stateTitle(value) }));
  let formEl = $state<HTMLFormElement>();

  function removePrice(index: number, origin?: Element | null) {
    draft.rows = draft.rows.filter((_, i) => i !== index);
    onRemovePrice();
    void focusAfterRemoval({
      index,
      origin,
      container: () => formEl,
      getItems: () => formEl?.querySelectorAll<HTMLButtonElement>('[data-remove-price]'),
      fallback: '[data-add-price]'
    });
  }
</script>

<form class="revision-form stack" bind:this={formEl} novalidate onsubmit={onSubmit}>
  <FormRequiredLegend />
  <fieldset class="stack" disabled={busy}>
    <div class="form-grid">
      <InputField
        label="Markup"
        error={fieldErrors.markup}
        inputmode="decimal"
        placeholder="1.25"
        required
        disabled={!canEdit}
        bind:value={draft.markup}
      />
      <DateTimeField
        label="Effective at"
        error={fieldErrors.effectiveAt}
        hint="Blank applies immediately."
        disabled={!canEdit}
        bind:value={draft.effectiveAt}
      />
    </div>
    {#each draft.rows as row, index (index)}
      <fieldset class="explicit-price">
        <legend>Explicit price {index + 1}</legend>
        <div class="form-grid">
          <SelectField
            label="Provider kind"
            error={fieldErrors[`providerKind-${index}`]}
            required
            options={kinds.map((option) => ({ value: option.kind, label: option.label }))}
            disabled={!canEdit}
            bind:value={row.providerKind}
            onchange={() => (row.vendorId = '')}
          />
          <SelectField
            label="Vendor scope"
            placeholder="All vendors"
            options={vendors
              .filter((vendor) => vendor.connector === row.providerKind)
              .map((vendor) => ({ value: vendor.id, label: vendor.name }))}
            disabled={!canEdit}
            bind:value={row.vendorId}
          />
          <InputField
            label="Model"
            error={fieldErrors[`model-${index}`]}
            required
            disabled={!canEdit}
            bind:value={row.model}
          />
          <SelectField label="Operation" options={operationOptions} disabled={!canEdit} bind:value={row.operation} />
          <PriceFields {canEdit} bind:values={draft.rows[index]} />
        </div>
        <Button
          variant="quiet"
          small
          data-remove-price
          disabled={!canEdit}
          srContext={row.model.trim() || `row ${index + 1}`}
          onclick={(event) => removePrice(index, event.currentTarget)}
        >
          Remove price
        </Button>
      </fieldset>
    {/each}
    <Button
      small
      class="self-start"
      data-add-price
      disabled={!canEdit}
      onclick={() => {
        draft.rows = [...draft.rows, emptyPriceRow(kinds[0]?.kind ?? '')];
      }}
    >
      Add explicit price
    </Button>
  </fieldset>
  <FormErrorSummary message={error} />
  <FormActions submit="Publish revision" busyLabel="Publishing…" {busy} disabled={!canEdit} />
</form>

<style>
  .revision-form {
    padding-block: 0.5rem;
  }
  legend {
    margin-bottom: 0.75rem;
    padding: 0;
    font-weight: 600;
  }
  .explicit-price > :global(.button) {
    margin-top: 0.75rem;
  }
</style>
