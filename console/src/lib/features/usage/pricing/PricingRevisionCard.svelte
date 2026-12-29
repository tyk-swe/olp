<script lang="ts">
  import EntityLink from '#lib/components/EntityLink.svelte';
  import EntityName from '#lib/components/EntityName.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { EntityLookup } from '#lib/domain/entityLookup.svelte.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { createQuery } from '@tanstack/svelte-query';
  import { getPricingRevision, pricingKeys, type PricingRevision, type PricingRevisionSummary } from './pricing.js';

  let {
    revision,
    users,
    providers
  }: { revision: PricingRevisionSummary; users?: EntityLookup; providers?: EntityLookup } = $props();

  let open = $state(false);

  const detail = createQuery(() => ({
    queryKey: pricingKeys.revision(revision.id),
    enabled: open,
    staleTime: Infinity,
    notifyOnChangeProps: 'all',
    queryFn: ({ signal }) => getPricingRevision(revision.id, signal)
  }));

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
</script>

<details class="card" bind:open>
  <summary>
    <span>
      <strong>Revision {revision.revision}</strong><small>
        Effective {formatDate(revision.effective_at)}
      </small><small>
        Created {formatDate(revision.created_at)} by
        {#if revision.created_by}
          <EntityName id={revision.created_by} lookup={users} inline interactive={false} />
        {:else}
          <span>System (automatic)</span>
        {/if}
      </small>{#if revision.source_name}<small>
          Published from
          <span class="mono">{revision.source_name}</span>
        </small>{/if}
    </span><StatusBadge label={`${revision.price_count} entries`} />
  </summary>
  {#if open}
    <div class="revision-body">
      {#if revision.created_by}
        <div>Created by <EntityName id={revision.created_by} lookup={users} inline /></div>
      {/if}
      <QueryView query={detail} loading="Loading prices…" retryLabel="Try again">
        <QueryTable
          emptyText="Add prices to this revision to calculate usage costs."
          rows={detail.data?.prices ?? []}
          key={(price, priceIndex) => `${price.provider_kind}:${price.model}:${price.operation}:${priceIndex}`}
          label={`Prices in revision ${revision.revision}`}
          caption={`Prices in revision ${revision.revision}`}
          columns={[
            'Provider / model',
            'Operation',
            'Input / million',
            'Cached input / million',
            'Cache write / million',
            'Write 5m / million',
            'Write 1h / million',
            'Output / million',
            'Unit',
            'Components',
            'Currency'
          ]}
        >
          {#snippet row(price)}
            {@const providerName = price.provider_id ? providers?.name(price.provider_id) : undefined}
            <td>
              <strong>
                {price.vendor_id ?? price.provider_kind}
              </strong>{#if price.provider_id}<small>
                  <EntityLink
                    kind="provider"
                    id={price.provider_id}
                    label={providerName ?? price.provider_id}
                    mono={!providerName}
                  />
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
          {/snippet}
        </QueryTable>
      </QueryView>
    </div>
  {/if}
</details>

<style>
  summary .mono {
    font-size: var(--text-caption);
    overflow-wrap: anywhere;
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
  .revision-body :global(.state-panel),
  .revision-body :global(.callout) {
    border-top: 1px solid var(--border-hairline);
    border-radius: 0;
  }
</style>
