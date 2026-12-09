<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import Button from '#lib/components/Button.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { holdsIncompleteDateTime } from '#lib/editing/dateInput.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { providerOptions } from '#lib/domain/providers/providerOptions.js';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import { notify } from '#lib/components/toasts.svelte.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import { cursorPaginationProps, emptyCursorHistory } from '#lib/listing/pagination.js';
  import { formatDate } from '#lib/format.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { providerQueries } from '#lib/domain/providers/queries.js';
  import { createDiscount, listDiscounts } from '#lib/features/usage/discounts.js';
  import { discountServerFields, emptyDiscountDraft, validateDiscount, type DiscountField } from './discountDraft';
  import { discountKeys } from '#lib/features/usage/discountKeys.js';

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
    <div class="form-grid">
      <SelectField
        label="Provider kind"
        error={create.fieldErrors.providerKind}
        options={(providerKinds.data ?? []).map((option) => ({ value: option.kind, label: option.label }))}
        disabled={!canEdit || providerKinds.isPending || providerKinds.isError}
        bind:value={draft.providerKind}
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
    </div>
    <FormErrorSummary message={create.error} />
    <Button type="submit" variant="primary" busy={create.busy} disabled={!canEdit || !draft.providerKind}>
      {create.busy ? 'Publishing…' : 'Publish discount'}
    </Button>
  </form>
  <QueryView
    query={discounts}
    loading="Loading discounts…"
    retryLabel="Try again"
    updating={discounts.isPlaceholderData}
    emptyWhen={!discounts.isPlaceholderData && !discounts.data?.items.length && pagination.history.length === 0}
  >
    {#snippet empty()}
      <EmptyState title="No discounts yet">
        Add a discount to reflect negotiated provider pricing in cost reports.
      </EmptyState>
    {/snippet}
    <ScrollTable label="Discounts" busy={discounts.isPlaceholderData}>
      <table class="data-table">
        <caption class="sr-only">Discounts, newest first</caption>
        <thead>
          <tr>
            <th scope="col">Scope</th><th scope="col">Multiplier</th><th scope="col"> Effective at </th><th scope="col">
              Created
            </th>
          </tr>
        </thead>
        <tbody>
          {#each discounts.data?.items ?? [] as discount (discount.id)}<tr>
              <td>{scope(discount)}</td><td>
                {discount.multiplier}
              </td><td>{formatDate(discount.effective_at)}</td><td>
                {formatDate(discount.created_at)}
              </td>
            </tr>{/each}
        </tbody>
      </table>
    </ScrollTable>
    <CursorPagination
      {...cursorPaginationProps(pagination, discounts.isPlaceholderData ? null : discounts.data?.nextCursor)}
      label="Discount pages"
    />
  </QueryView>
</section>
