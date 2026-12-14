<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import Button from '#lib/components/Button.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { holdsIncompleteDateTime } from '#lib/editing/dateInput.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { providerOptions } from '#lib/domain/providers/queries.js';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import { notify } from '#lib/components/toasts.svelte.js';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import { emptyCursorHistory } from '#lib/listing/pagination.js';
  import { formatDate } from '#lib/format.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { providerQueries } from '#lib/domain/providers/queries.js';
  import { createDiscount, listDiscounts } from './discounts.js';
  import { discountServerFields, emptyDiscountDraft, validateDiscount, type DiscountField } from './discountDraft.js';
  import { discountKeys } from './discounts.js';

  const create = useMutation<DiscountField>();
  const queryClient = useQueryClient();
  const access = useRole();
  const canEdit = $derived(access.allows('POST /api/v1/pricing/discounts'));

  let draft = $state(emptyDiscountDraft());
  const pagination = $state(emptyCursorHistory());

  const providerKinds = createQuery(providerQueries.kinds);
  const providerVendors = createQuery(providerQueries.vendors);

  $effect(() => {
    if (!draft.providerKind && providerKinds.data?.[0]) draft.providerKind = providerKinds.data[0].kind;
  });

  const discounts = createQuery(() => {
    const cursor = pagination.cursor;
    return {
      queryKey: discountKeys.page(cursor),
      queryFn: ({ signal }) => listDiscounts(cursor, signal),
      placeholderData: keepPreviousData
    };
  });

  const empty = $derived(
    !discounts.isPlaceholderData && !discounts.data?.items.length && pagination.history.length === 0
  );

  function scope(discount: { provider_kind: string; vendor_id: string | null; provider_name?: string | null }): string {
    if (discount.provider_name) return `${discount.provider_kind} / ${discount.provider_name}`;
    if (discount.vendor_id) return `${discount.provider_kind} / ${discount.vendor_id}`;
    return discount.provider_kind;
  }

  async function addDiscount(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    if (!canEdit || create.busy) return;
    const checked = validateDiscount($state.snapshot(draft), holdsIncompleteDateTime(form));
    if (!create.check(checked)) return focusFormError(form);
    const accepted = await create.submit(
      checked.value,
      (input, requestId) => createDiscount(input, requestId),
      async () => {
        notify('Discount published. New usage will price under it.');
        draft = { ...draft, multiplier: '', providerId: '' };
        await queryClient.invalidateQueries({ queryKey: discountKeys.all });
      },
      { serverFields: discountServerFields }
    );
    if (!accepted) await focusFormError(form);
  }
</script>

<section aria-labelledby="discounts-title">
  <h2 class="sr-only" id="discounts-title">Provider cost discounts</h2>
  <p class="section-help">
    Discounts multiply provider cost, cannot be edited once published, and the newest one for a scope wins. Publish a
    multiplier of 1 to end a scope.
  </p>
  {#if !canEdit}<ReadOnlyNote>Your role can view discounts but not publish them.</ReadOnlyNote>{/if}
  <form class="card stack-card" novalidate onsubmit={addDiscount}>
    <fieldset class="form-grid" disabled={create.busy}>
      <SelectField
        label="Provider kind"
        error={create.fieldErrors.providerKind}
        options={(providerKinds.data ?? []).map((option) => ({ value: option.kind, label: option.label }))}
        disabled={!canEdit || providerKinds.isPending || providerKinds.isError}
        bind:value={draft.providerKind}
        onchange={() => (draft.vendorId = '')}
      />
      <SelectField
        label="Vendor scope"
        error={create.fieldErrors.vendorId}
        placeholder="All vendors using this connector"
        options={(providerVendors.data ?? [])
          .filter((vendor) => vendor.connector === draft.providerKind)
          .map((vendor) => ({ value: vendor.id, label: vendor.name }))}
        disabled={!canEdit}
        bind:value={draft.vendorId}
      />
      <FormField label="Provider" error={create.fieldErrors.providerId}>
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            source={providerOptions}
            bind:value={draft.providerId}
            emptyLabel="Every provider of this kind"
            disabled={!canEdit}
          />
        {/snippet}
      </FormField>
      <InputField
        label="Multiplier"
        error={create.fieldErrors.multiplier}
        hint="Provider cost is multiplied by this; 1 ends the scope."
        inputmode="decimal"
        placeholder="0.90"
        required
        disabled={!canEdit}
        bind:value={draft.multiplier}
      />
      <InputField
        label="Effective at"
        error={create.fieldErrors.effectiveAt}
        hint="Leave blank to apply immediately."
        type="datetime-local"
        disabled={!canEdit}
        bind:value={draft.effectiveAt}
      />
    </fieldset>
    <FormErrorSummary message={create.error} />
    <Button type="submit" variant="primary" busy={create.busy} disabled={!canEdit || !draft.providerKind}>
      {create.busy ? 'Publishing…' : 'Publish discount'}
    </Button>
  </form>
  <QueryTable
    query={discounts}
    rows={discounts.data?.items}
    key={(discount) => discount.id}
    label="Discounts"
    loading="Loading discounts…"
    columns={['Scope', 'Multiplier', 'Effective at', 'Created']}
    caption="Discounts, newest first"
    emptyTitle="No discounts yet"
    emptyText="Add a discount to reflect negotiated provider pricing in cost reports."
    emptyWhen={empty}
    retryLabel="Try again"
    busy={discounts.isPlaceholderData}
    pages={empty ? undefined : { state: pagination, next: discounts.data?.nextCursor, label: 'Discount pages' }}
  >
    {#snippet row(discount)}
      <td>{scope(discount)}</td>
      <td>{discount.multiplier}</td>
      <td>{formatDate(discount.effective_at)}</td>
      <td>{formatDate(discount.created_at)}</td>
    {/snippet}
  </QueryTable>
</section>
