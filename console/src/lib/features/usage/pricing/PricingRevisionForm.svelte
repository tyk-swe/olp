<script lang="ts">
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import Button from '#lib/components/Button.svelte';
  import { errorMessage } from '#lib/management/http.js';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { providerOptions, type ProviderKind, type ProviderVendor } from '#lib/domain/providers/api.js';
  import PriceFields from './PriceFields.svelte';
  import { OPERATION_KINDS } from '#lib/management/enums.js';
  import { stateTitle } from '#lib/format.js';
  import type { PricingRevisionFormValues } from './pricingRevisionDraft.js';

  let {
    form = $bindable(),
    canEdit,
    busy,
    limitsEnforced,
    kindsQuery,
    vendors,
    onSubmit
  }: {
    form: PricingRevisionFormValues;
    canEdit: boolean;
    busy: boolean;
    limitsEnforced: boolean;
    kindsQuery: {
      isPending: boolean;
      isError: boolean;
      isFetching?: boolean;
      error: unknown;
      data?: { kind: ProviderKind; label: string }[];
      refetch: () => Promise<unknown>;
    };
    vendors: ProviderVendor[];
    onSubmit: (event: SubmitEvent) => void;
  } = $props();

  const operationOptions = OPERATION_KINDS.map((value) => ({ value, label: stateTitle(value) }));
</script>

<form novalidate class="card stack-card" onsubmit={onSubmit}>
  <FormRequiredLegend />
  <div class="form-grid">
    <FormField label="Provider kind" error={kindsQuery.isError ? errorMessage(kindsQuery.error) : undefined}>
      {#snippet control(attributes)}
        <SelectField
          inline
          {...attributes}
          label="Provider kind"
          bind:value={form.providerKind}
          onchange={() => {
            form.vendorId = '';
          }}
          disabled={!canEdit || kindsQuery.isPending || kindsQuery.isError}
          options={(kindsQuery.data ?? []).map((option) => ({ value: option.kind, label: option.label }))}
        />
        {#if kindsQuery.isPending}<Skeleton inline label="Loading provider capabilities…" />
        {:else if kindsQuery.isError}
          <Button
            busy={Boolean(kindsQuery.isFetching)}
            small
            disabled={Boolean(kindsQuery.isFetching)}
            onclick={() => kindsQuery.refetch()}
          >
            Retry
          </Button>
        {/if}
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
    <InputField label="Currency" required disabled={!canEdit} full bind:value={form.currency} />
    <DateTimeField label="Effective at" required disabled={!canEdit} full bind:value={form.effectiveAt} />
  </div>
  <FormActions
    sticky
    submit="Create pricing revision"
    busyLabel="Creating…"
    {busy}
    disabled={!canEdit || !limitsEnforced || !form.providerKind || kindsQuery.isError}
  />
</form>
