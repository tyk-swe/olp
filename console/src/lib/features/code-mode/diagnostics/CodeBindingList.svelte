<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import TruncatedValue from '#lib/components/TruncatedValue.svelte';
  import { formatDate } from '#lib/format.js';
  import type { CodeBinding } from '#lib/features/code-mode/api.js';
  import { shortId, type CodeDirectory } from '#lib/features/code-mode/inventory.js';
  import ResourceCard from '#lib/features/code-mode/ResourceCard.svelte';

  let {
    items,
    directory,
    allowed,
    retiringKey,
    stale,
    onShowAttempts,
    onRetire
  }: {
    items: CodeBinding[];
    directory?: CodeDirectory;
    allowed: boolean;
    retiringKey: string | null;
    stale: boolean;
    onShowAttempts?: (bindingId: string) => void;
    onRetire: (item: CodeBinding) => void;
  } = $props();

  function accountName(id: string | null | undefined): string {
    if (!id) return 'None';
    return directory?.accounts.get(id)?.name ?? shortId(id);
  }
</script>

{#each items as item (item.id)}
  {@const route = directory?.routes.get(item.route_id)}
  {@const keyName = directory?.keys.get(item.api_key_id)}
  {#snippet actions()}
    {#if onShowAttempts}
      <Button small disabled={stale} srContext={`for ${item.conversation}`} onclick={() => onShowAttempts(item.id)}>
        View attempts
      </Button>
    {/if}
    {#if allowed && !item.retired_at}
      <Button
        variant="danger"
        small
        busy={retiringKey === item.id}
        disabled={stale || !!retiringKey}
        srContext={item.conversation}
        onclick={() => onRetire(item)}
      >
        {retiringKey === item.id ? 'Retiring…' : 'Retire tree'}
      </Button>
    {/if}
  {/snippet}
  <ResourceCard
    title={item.conversation}
    actions={onShowAttempts || (allowed && !item.retired_at) ? actions : undefined}
  >
    <div class="badges">
      <StatusBadge label={item.retired_at ? 'Retired' : 'Active pin'} tone={item.retired_at ? 'neutral' : 'success'} />
    </div>
    <dl class="detail-list">
      <dt>Route & key</dt>
      <dd>
        {route ? `/code/${route.slug}` : shortId(item.route_id)} · {keyName ?? shortId(item.api_key_id)}
      </dd>
      <dt>First target</dt>
      <dd>
        {item.paid_provider_id
          ? `Paid API (${shortId(item.paid_provider_id)})`
          : `${accountName(item.account_id)} (${item.principal})`}
      </dd>
      <dt>Model pins</dt>
      <dd>
        {item.pins
          .map(
            (pin) =>
              `${pin.model} -> ${pin.paid_provider_id ? shortId(pin.paid_provider_id) : accountName(pin.account_id)}`
          )
          .join(', ') || 'No model served yet'}
      </dd>
      <dt>Created</dt>
      <dd>
        {formatDate(item.created_at)}
        {#if item.retired_at}
          · Retired {formatDate(item.retired_at)}
        {/if}
      </dd>
      <dt>Binding ID</dt>
      <dd class="id-cell">
        <TruncatedValue value={item.id} display={shortId(item.id)} label="Binding ID" mono />
        <CopyButton value={item.id} label="Copy" context="binding ID" class="button button-quiet button-sm" />
      </dd>
      <dt>Root ID</dt>
      <dd class="id-cell">
        <TruncatedValue value={item.root_id} display={shortId(item.root_id)} label="Root ID" mono />
        <CopyButton value={item.root_id} label="Copy" context="root ID" class="button button-quiet button-sm" />
      </dd>
    </dl>
  </ResourceCard>
{/each}

<style>
  .badges {
    margin-bottom: 0.5rem;
  }

  .id-cell {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.35rem;
  }
</style>
