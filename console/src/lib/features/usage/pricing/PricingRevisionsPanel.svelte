<script lang="ts">
  import ScrollTable from '#lib/components/ScrollTable.svelte';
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
  import PricingRevisionForm from './PricingRevisionForm.svelte';
  import { emptyPriceFields } from './priceEntry.js';
  import { preparePricingRevision, pricingFormResets, type PricingRevisionFormValues } from './pricingRevisionDraft.js';
  import { cursorPaginationProps, emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import { dateTimeLocalValue, formatDate, stateTitle } from '#lib/format.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';

  import { createPricingRevision, listPricing, pricingKeys, type PricingRevision } from './pricing.js';

  function extraComponents(price: PricingRevision['prices'][number]): string {
    const parts: string[] = [];
    for (const [key, label] of [
      ['audio_input_per_million', 'audio in'],
      ['cached_audio_input_per_million', 'cached audio'],
      ['audio_output_per_million', 'audio out'],
      ['image_input_per_million', 'image in'],
      ['cached_image_input_per_million', 'cached image'],
      ['image_output_per_million', 'image out'],
      ['training_per_million', 'training / million'],
      ['storage_per_gib_day', 'storage / GiB-day'],
      ['cache_storage_per_million_token_hour', 'cache storage / million token-hours'],
      ['per_request', 'per request'],
      ['batch_multiplier', 'batch']
    ] as const) {
      if ((price as Record<string, unknown>)[key] != null)
        parts.push(`${label} ${(price as Record<string, unknown>)[key]}`);
    }
    if (price.tool_calls && Object.keys(price.tool_calls).length)
      parts.push(`tools ${Object.keys(price.tool_calls).join(', ')}`);
    if (price.container_per_session)
      for (const [tier, fee] of Object.entries(price.container_per_session))
        parts.push(`container ${tier} / session ${fee}`);
    if (price.tiers?.length) parts.push(`${price.tiers.length} tiers`);
    if (price.windows?.time_zone) parts.push(`windows ${price.windows.time_zone}`);
    return parts.join(' · ');
  }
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
        await queryClient.invalidateQueries({ queryKey: pricingKeys.pages() });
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
          <details class="card">
            <summary>
              <span>
                <strong>Revision {revision.revision}</strong><small>
                  Effective {formatDate(revision.effective_at)}
                </small><small>
                  Created {formatDate(revision.created_at)} by
                  {#if revision.created_by}
                    <span class="mono">{revision.created_by}</span>
                  {:else}
                    <span>System (automatic)</span>
                  {/if}
                </small>{#if revision.source_name}<small>
                    Published from
                    <span class="mono">{revision.source_name}</span>
                  </small>{/if}
              </span><span class="badge">
                {revision.prices.length} entries
              </span>
            </summary>
            <ScrollTable label={`Prices in revision ${revision.revision}`}>
              <table class="data-table">
                <caption class="sr-only">
                  Prices in revision {revision.revision}
                </caption>
                <thead>
                  <tr>
                    <th scope="col">Provider / model</th><th scope="col"> Operation </th><th scope="col">
                      Input / million
                    </th><th scope="col"> Cached input / million </th><th scope="col">Cache write / million</th><th
                      scope="col"
                    >
                      Write 5m / million
                    </th><th scope="col">Write 1h / million</th><th scope="col"> Output / million </th><th scope="col">
                      Unit
                    </th><th scope="col"> Components </th><th scope="col">Currency</th>
                  </tr>
                </thead>
                <tbody>
                  {#each revision.prices as price, priceIndex (`${price.provider_kind}:${price.model}:${price.operation}:${priceIndex}`)}<tr>
                      <td>
                        <strong>
                          {price.vendor_id ?? price.provider_kind}
                        </strong>{#if price.provider_id}<small>
                            {price.provider_id}
                          </small>{/if}<small>{price.model}</small>
                      </td><td>{stateTitle(price.operation)}</td><td>
                        {price.input_per_million ?? '—'}
                      </td><td>
                        {price.cached_input_per_million ?? 'Billed as input'}
                      </td><td>
                        {price.cache_write_input_per_million ?? 'Billed as input'}
                      </td><td>
                        {price.cache_write_5m_input_per_million ?? '—'}
                      </td><td>
                        {price.cache_write_1h_input_per_million ?? '—'}
                      </td><td>{price.output_per_million ?? '—'}</td><td>
                        {price.unit_price ?? '—'}
                      </td><td>{extraComponents(price) || '—'}</td><td>
                        {price.currency}
                      </td>
                    </tr>{/each}
                </tbody>
              </table>
            </ScrollTable>
          </details>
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
  summary .mono {
    font-size: var(--text-caption);
    overflow-wrap: anywhere;
  }
  .revision-list {
    display: grid;
    gap: 0.75rem;
    margin-top: 1.5rem;
  }
  details {
    overflow: hidden;
  }
  details :global(.scroll-table) {
    margin-top: 0;
  }
  details :global(.table-shell) {
    border: 0;
    border-top: 1px solid var(--border-hairline);
    border-radius: 0;
  }
  summary {
    display: flex;
    min-height: 3.5rem;
    align-items: center;
    justify-content: space-between;
    gap: 1rem;
    padding: 0.75rem var(--pad-card);
    cursor: pointer;
  }
  summary strong,
  summary small,
  td strong,
  td small {
    display: block;
  }
  summary small,
  td small {
    color: var(--foreground-muted);
  }
</style>
