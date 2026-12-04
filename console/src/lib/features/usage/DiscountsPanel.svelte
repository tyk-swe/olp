<script lang="ts">
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import { holdsIncompleteDateTime } from '#lib/editing/dateInput.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { providerOptions } from '#lib/domain/providers/providerOptions.js';
  import {
    createQuery,
    keepPreviousData,
    useQueryClient
  } from '@tanstack/svelte-query';
  import { notify } from '#lib/components/toasts.svelte.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import {
    cursorPaginationProps,
    emptyCursorHistory
  } from '#lib/listing/pagination.js';
  import { errorMessage } from '#lib/management/http.js';
  import { formatDate } from '#lib/format.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { providerQueries } from '#lib/domain/providers/queries.js';
  import {
    createDiscount,
    listDiscounts
  } from '#lib/features/usage/discounts.js';
  import {
    discountServerFields,
    emptyDiscountDraft,
    validateDiscount,
    type DiscountField
  } from './discountDraft';
  import { discountKeys } from '#lib/features/usage/discountKeys.js';

  const create = useMutation<DiscountField>();
  const queryClient = useQueryClient();
  const services = useServiceCapabilities();
  const access = useRole();
  const canEdit = $derived(access.allows('POST /api/v1/pricing/discounts'));

  let draft = $state(emptyDiscountDraft());
  const pagination = $state(emptyCursorHistory());

  const providerKinds = createQuery(() => ({
    ...providerQueries.kinds(),
    enabled: services.gatewayAvailable
  }));
  const providerVendors = createQuery(providerQueries.vendors);

  $effect(() => {
    if (!draft.providerKind && providerKinds.data?.[0])
      draft.providerKind = providerKinds.data[0].kind;
  });

  const discounts = createQuery(() => {
    const cursor = pagination.cursor;
    return {
      queryKey: discountKeys.page(cursor),
      queryFn: ({ signal }) => listDiscounts(cursor, signal),
      placeholderData: keepPreviousData
    };
  });

  function scope(discount: {
    provider_kind: string;
    vendor_id: string | null;
    provider_name?: string | null;
  }): string {
    if (discount.provider_name)
      return `${discount.provider_kind} / ${discount.provider_name}`;
    if (discount.vendor_id)
      return `${discount.provider_kind} / ${discount.vendor_id}`;
    return discount.provider_kind;
  }

  async function addDiscount(
    event: SubmitEvent & { currentTarget: HTMLFormElement }
  ) {
    event.preventDefault();
    const form = event.currentTarget;
    if (!canEdit || create.busy) return;
    const checked = validateDiscount(
      $state.snapshot(draft),
      holdsIncompleteDateTime(form)
    );
    if (!create.check(checked)) return focusFormError(form);
    const accepted = await create.submit(
      checked.value,
      (input, requestId) => createDiscount(input, requestId),
      async () => {
        notify('Discount published. New usage will price under it.');
        draft = { ...draft, multiplier: '', providerId: '' };
        await queryClient.invalidateQueries({
          queryKey: discountKeys.all
        });
      },
      { serverFields: discountServerFields }
    );
    if (!accepted) await focusFormError(form);
  }
</script>

<section aria-labelledby="discounts-title">
  <h2 class="sr-only" id="discounts-title">Provider cost discounts</h2>
  <p class="section-help">
    Discounts multiply provider cost, cannot be edited once published, and the
    newest one for a scope wins. Publish a multiplier of 1 to end a scope.
  </p>
  {#if !canEdit}<ReadOnlyNote>
      Your role can view discounts but not publish them.
    </ReadOnlyNote>{/if}
  <form class="card stack-card" novalidate onsubmit={addDiscount}>
    <div class="form-grid">
      <FormField label="Provider kind" error={create.fieldErrors.providerKind}>
        {#snippet control(attributes)}
          <select
            {...attributes}
            bind:value={draft.providerKind}
            disabled={!canEdit ||
              providerKinds.isPending ||
              providerKinds.isError}
          >
            {#each providerKinds.data ?? [] as option (option.kind)}<option
                value={option.kind}
              >
                {option.label}
              </option>{/each}
          </select>
        {/snippet}
      </FormField>
      <FormField label="Vendor scope" error={create.fieldErrors.vendorId}>
        {#snippet control(attributes)}
          <select
            {...attributes}
            bind:value={draft.vendorId}
            disabled={!canEdit}
          >
            <option value="">
              All vendors using this connector
            </option>{#each (providerVendors.data ?? []).filter((vendor) => vendor.connector === draft.providerKind) as vendor (vendor.id)}<option
                value={vendor.id}
              >
                {vendor.name}
              </option>{/each}
          </select>
        {/snippet}
      </FormField>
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
      <FormField label="Multiplier" error={create.fieldErrors.multiplier}>
        {#snippet control(attributes)}
          <input
            {...attributes}
            bind:value={draft.multiplier}
            inputmode="decimal"
            placeholder="0.90"
            required
            disabled={!canEdit}
          /><small>
            Provider cost is multiplied by this; 1 ends the scope.
          </small>
        {/snippet}
      </FormField>
      <FormField label="Effective at" error={create.fieldErrors.effectiveAt}>
        {#snippet control(attributes)}
          <input
            {...attributes}
            aria-describedby={[
              attributes['aria-describedby'],
              'discount-effective-help'
            ]
              .filter(Boolean)
              .join(' ')}
            bind:value={draft.effectiveAt}
            type="datetime-local"
            disabled={!canEdit}
          /><small id="discount-effective-help">
            Leave blank to apply immediately.
          </small>
        {/snippet}
      </FormField>
    </div>
    {#if create.error}<p
        class="inline-problem"
        role="alert"
        tabindex="-1"
        data-error-summary
      >
        {create.error}
      </p>{/if}
    <button
      class="button button-primary"
      type="submit"
      disabled={!canEdit || create.busy || !draft.providerKind}
    >
      {create.busy ? 'Publishing…' : 'Publish discount'}
    </button>
  </form>
  <QueryView
    query={discounts}
    loading="Loading discounts…"
    failure={errorMessage(discounts.error)}
    retryLabel="Try again"
    updating={discounts.isPlaceholderData}
    emptyWhen={!discounts.isPlaceholderData &&
      !discounts.data?.items.length &&
      pagination.history.length === 0}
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
            <th scope="col">Scope</th><th scope="col">Multiplier</th><th
              scope="col"
            >
              Effective at
            </th><th scope="col">Created</th>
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
      {...cursorPaginationProps(
        pagination,
        discounts.isPlaceholderData ? null : discounts.data?.nextCursor
      )}
      label="Discount pages"
    />
  </QueryView>
</section>
