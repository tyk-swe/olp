<script lang="ts">
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import {
    createQuery,
    keepPreviousData,
    useQueryClient
  } from '@tanstack/svelte-query';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import PricingRevisionForm from './PricingRevisionForm.svelte';
  import {
    emptyPriceFields,
    preparePricingRevision,
    pricingFormResets,
    type PricingRevisionFormValues,
    extraComponents
  } from './priceEntry';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import {
    cursorPaginationProps,
    emptyCursorHistory,
    resetCursor
  } from '#lib/listing/pagination.js';
  import { errorMessage } from '#lib/management/http.js';
  import { dateTimeLocalValue, formatDate, stateTitle } from '#lib/format.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';

  import { createPricingRevision, listPricing } from './pricing';
  import { pricingKeys } from './pricingKeys';
  import { providerQueries } from '#lib/domain/providers/queries.js';

  const CREATE_FAILED = 'The pricing revision could not be created.';

  const create = useMutation();

  let problem = $state('');

  const queryClient = useQueryClient();
  const services = useServiceCapabilities();
  const access = useRole();
  const canEditPricing = $derived(access.can('pricing.update'));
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
  const providerKinds = createQuery(() => ({
    ...providerQueries.kinds(),
    enabled: services.gatewayAvailable
  }));

  $effect(() => {
    if (!form.providerKind && providerKinds.data?.[0])
      form.providerKind = providerKinds.data[0].kind;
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
    problem = '';
    const submitted = $state.snapshot(form);
    const prepared = preparePricingRevision(submitted);
    if (!prepared.ok) {
      problem = errorMessage(prepared.error, CREATE_FAILED);
      return;
    }
    await create.submit(
      prepared.value,
      (input, requestId) =>
        createPricingRevision(input.effectiveAt, input.prices, requestId),
      async () => {
        notify(
          'Pricing revision created. New usage will use the effective revision.'
        );
        Object.assign(
          form,
          pricingFormResets($state.snapshot(form), submitted, new Date())
        );
        resetCursor(pricingPagination);
        // The query observes the first page only once its options update, so
        // mark every cached page stale rather than refetching the current one.
        await queryClient.invalidateQueries({ queryKey: pricingKeys.pages() });
      },
      {
        failure: (cause, stage) => {
          problem =
            stage === 'accept'
              ? `Pricing revision created, but refreshing failed. ${errorMessage(cause)}`
              : errorMessage(cause, CREATE_FAILED);
          return '';
        }
      }
    );
  }
</script>

{#if services.gatewayAvailable}
  <section aria-labelledby="pricing-title">
    <h2 class="sr-only" id="pricing-title">Pricing revisions</h2>
    <p class="section-help">
      Prices are exact decimals, and a missing price stays visibly unpriced
      instead of counting as zero. An empty cached input rate bills cached
      tokens at the full input rate.
    </p>
    {#if !canEditPricing}<ReadOnlyNote>
        Your role can view pricing revisions but not create them.
      </ReadOnlyNote>{/if}
    {#if problem}<Callout tone="danger">{problem}</Callout>{/if}
    <PricingRevisionForm
      bind:form
      canEdit={canEditPricing}
      busy={create.busy}
      limitsEnforced={services.limitsEnforced}
      kindsPending={providerKinds.isPending}
      kindsError={providerKinds.isError}
      kinds={providerKinds.data ?? []}
      vendors={providerVendors.data ?? []}
      onSubmit={addPricing}
    />

    {#if services.pending}
      <Skeleton label="Loading installation capabilities…" />
    {:else if services.error}<Callout tone="danger">
        Installation capabilities are unavailable, so pricing revisions cannot
        be listed.
        {#snippet actions()}<button
            class="button button-secondary"
            type="button"
            onclick={() => services.retry()}
          >
            Try again
          </button>{/snippet}
      </Callout>
    {:else if !services.limitsEnforced}<EmptyState
        title="Pricing revisions unavailable"
      >
        Pricing revisions become available once limits and accounting are
        enforced by this installation.
      </EmptyState>
    {:else}
      <QueryView
        query={pricing}
        loading="Loading revisions…"
        failure={errorMessage(pricing.error)}
        retryLabel="Try again"
        updating={pricing.isPlaceholderData}
        emptyWhen={!pricing.isPlaceholderData &&
          pricing.data?.items.length === 0 &&
          pricingPagination.history.length === 0}
      >
        {#snippet empty()}
          <EmptyState title="No pricing revisions">
            Usage cost will be marked unpriced.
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
                    <span class="mono">{revision.created_by}</span>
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
                      <th scope="col">Provider / model</th><th scope="col">
                        Operation
                      </th><th scope="col">Input / million</th><th scope="col">
                        Cached input / million
                      </th><th scope="col">Cache write / million</th><th
                        scope="col"
                      >
                        Write 5m / million
                      </th><th scope="col">Write 1h / million</th><th
                        scope="col"
                      >
                        Output / million
                      </th><th scope="col">Unit</th><th scope="col">
                        Components
                      </th><th scope="col">Currency</th>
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
                          {price.cache_write_input_per_million ??
                            'Billed as input'}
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
          {...cursorPaginationProps(
            pricingPagination,
            pricing.isPlaceholderData ? null : pricing.data?.nextCursor
          )}
          label="Pricing revision pages"
        />
      </QueryView>
    {/if}
  </section>
{/if}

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
