<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import PricingRevisionCard from './PricingRevisionCard.svelte';
  import PricingRevisionForm from './PricingRevisionForm.svelte';
  import { emptyPriceFields } from './priceEntry.js';
  import { preparePricingRevision, pricingFormResets, type PricingRevisionFormValues } from './pricingRevisionDraft.js';
  import { cursorPaginationProps, emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import { dateTimeLocalValue } from '#lib/format.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';

  import { createPricingRevision, listPricing, pricingKeys } from './pricing.js';
  import { providerLookup, userLookup } from '#lib/domain/entityLookup.svelte.js';
  import { providerQueries } from '#lib/domain/providers/api.js';

  const CREATE_FAILED = 'The pricing revision could not be created.';

  const create = useMutation();

  const queryClient = useQueryClient();
  const services = useServiceCapabilities();
  const access = useRole();
  const canEditPricing = $derived(access.allows('POST /api/v1/pricing/revisions'));
  let form = $state<PricingRevisionFormValues>({
    providerKind: null,
    vendorId: '',
    providerId: '',
    model: '',
    operation: 'generation',
    currency: 'USD',
    effectiveAt: dateTimeLocalValue(new Date()),
    ...emptyPriceFields()
  });
  const pricingPagination = $state(emptyCursorHistory());

  const providerVendors = createQuery(providerQueries.vendors);
  const providerKinds = createQuery(providerQueries.kinds);
  const users = userLookup(() => services.limitsEnforced);
  const providers = providerLookup(() => services.limitsEnforced);

  $effect(() => {
    if (!form.providerKind && providerKinds.data?.[0]) form.providerKind = providerKinds.data[0].kind;
  });

  const pricing = createQuery(() => {
    // The page a key names, so a fetch never stores another page under it.
    const cursor = pricingPagination.cursor;
    return {
      queryKey: pricingKeys.page(cursor),
      enabled: services.limitsEnforced,
      queryFn: ({ signal }) => listPricing(cursor, signal),
      placeholderData: keepPreviousData
    };
  });

  async function addPricing(event: SubmitEvent) {
    event.preventDefault();
    if (!canEditPricing || create.busy) return;
    const submitted = $state.snapshot(form);
    const prepared = preparePricingRevision(submitted);
    if (!create.check(prepared)) return;
    await create.submit(
      prepared.value,
      (input, requestId) => createPricingRevision(input.effectiveAt, input.prices, requestId),
      async () => {
        notify('Pricing revision created. New usage will use the effective revision.');
        Object.assign(form, pricingFormResets($state.snapshot(form), submitted, new Date()));
        resetCursor(pricingPagination);
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: pricingKeys.pages() }),
          queryClient.invalidateQueries({ queryKey: pricingKeys.latest() })
        ]);
      },
      { acceptPrefix: 'Pricing revision created, but refreshing failed.', fallback: CREATE_FAILED }
    );
  }
</script>

<section aria-labelledby="pricing-title">
  <h2 class="sr-only" id="pricing-title">Pricing revisions</h2>
  <FormErrorSummary message={create.error} />
  <PricingRevisionForm
    bind:form
    canEdit={canEditPricing}
    busy={create.busy}
    limitsEnforced={services.limitsEnforced}
    kindsQuery={providerKinds}
    vendors={providerVendors.data ?? []}
    onSubmit={addPricing}
  />

  {#if services.pending}
    <Skeleton label="Loading installation capabilities…" />
  {:else if services.error}<Callout tone="danger">
      Installation capabilities are unavailable, so pricing revisions cannot be listed.
      {#snippet actions()}<Button onclick={() => services.retry()}>Try again</Button>{/snippet}
    </Callout>
  {:else if !services.limitsEnforced}<EmptyState title="Pricing revisions unavailable">
      Requires limits and accounting enforcement.
    </EmptyState>
  {:else}
    <QueryView
      query={pricing}
      loading="Loading revisions…"
      retryLabel="Try again"
      updating={pricing.isPlaceholderData}
      emptyWhen={!pricing.isPlaceholderData &&
        pricing.data?.items.length === 0 &&
        pricingPagination.history.length === 0}
    >
      {#snippet empty()}
        <EmptyState title="No pricing revisions">
          Publish a pricing revision above or from a pricing source snapshot to track model rates.
        </EmptyState>
      {/snippet}
      <div class="revision-list" aria-busy={pricing.isPlaceholderData}>
        {#each pricing.data?.items ?? [] as revision (revision.id)}
          <PricingRevisionCard {revision} {users} {providers} />
        {/each}
      </div>
      <CursorPagination
        {...cursorPaginationProps(pricingPagination, pricing.isPlaceholderData ? null : pricing.data?.nextCursor)}
        label="Pricing revision pages"
      />
    </QueryView>
  {/if}
</section>

<style>
  .revision-list {
    display: grid;
    gap: 0.75rem;
    margin-top: 1.5rem;
  }
</style>
