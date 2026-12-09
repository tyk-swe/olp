<script lang="ts">
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { providerOptions } from '#lib/domain/providers/providerOptions.js';
  import PriceFields from './PriceFields.svelte';
  import { OPERATION_KINDS } from '#lib/management/enums.js';
  import { stateTitle } from '#lib/format.js';
  import type { ProviderKind, ProviderVendor } from '#lib/domain/providers/api.js';
  import type { PricingRevisionFormValues } from './pricingRevisionDraft.js';

  let {
    form = $bindable(),
    canEdit,
    busy,
    limitsEnforced,
    kindsPending,
    kindsError,
    kinds,
    vendors,
    onSubmit
  }: {
    form: PricingRevisionFormValues;
    canEdit: boolean;
    busy: boolean;
    limitsEnforced: boolean;
    kindsPending: boolean;
    kindsError: boolean;
    kinds: { kind: ProviderKind; label: string }[];
    vendors: ProviderVendor[];
    onSubmit: (event: SubmitEvent) => void;
  } = $props();

  const operationOptions = OPERATION_KINDS.map((value) => ({ value, label: stateTitle(value) }));
</script>

<form class="card stack-card" onsubmit={onSubmit}>
  <div class="form-grid">
    <FormField label="Provider kind">
      {#snippet control(attributes)}
        <select
          {...attributes}
          bind:value={form.providerKind}
          onchange={() => {
            form.vendorId = '';
          }}
          disabled={!canEdit || kindsPending || kindsError}
        >
          {#each kinds as option (option.kind)}<option value={option.kind}>{option.label}</option>{/each}
        </select>
        {#if kindsPending}<small>Loading provider capabilities…</small>
        {:else if kindsError}<small class="inline-problem">
            Provider capabilities are unavailable; pricing changes are disabled.
          </small>{/if}
      {/snippet}
    </FormField>
    <SelectField
      label="Vendor scope"
      placeholder="All vendors using this connector"
      options={vendors
        .filter((vendor) => vendor.connector === form.providerKind)
        .map((vendor) => ({ value: vendor.id, label: vendor.name }))}
      disabled={!canEdit}
      bind:value={form.vendorId}
    />
    <FormField label="Only for provider">
      {#snippet control(attributes)}
        <EntityPicker
          {...attributes}
          source={providerOptions}
          emptyLabel="Every provider of this kind"
          disabled={!canEdit}
          bind:value={form.providerId}
        />
      {/snippet}
    </FormField>
    <InputField label="Upstream model" required disabled={!canEdit} bind:value={form.model} />
    <SelectField label="Operation" options={operationOptions} disabled={!canEdit} bind:value={form.operation} />
    <PriceFields {canEdit} bind:values={form} />
    <InputField label="Currency" maxlength={3} required disabled={!canEdit} full bind:value={form.currency} />
    <InputField
      label="Effective at"
      type="datetime-local"
      required
      disabled={!canEdit}
      full
      bind:value={form.effectiveAt}
    />
  </div>
  <FormActions
    sticky
    submit="Create pricing revision"
    busyLabel="Creating…"
    {busy}
    disabled={!canEdit || !limitsEnforced || !form.providerKind || kindsError}
  />
</form>

<style>
  small {
    font-size: var(--text-caption);
  }
</style>
