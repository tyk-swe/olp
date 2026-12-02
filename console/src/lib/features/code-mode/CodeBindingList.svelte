<script lang="ts">
  import CopyButton from '#lib/components/CopyButton.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { formatDate } from '#lib/format.js';
  import type { CodeBinding } from '#lib/features/code-mode/api.js';
  import { shortId, type CodeDirectory } from './inventory';
  import ResourceCard from './ResourceCard.svelte';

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
      <button
        type="button"
        class="button button-secondary button-sm"
        disabled={stale}
        onclick={() => onShowAttempts(item.id)}
      >
        View attempts
      </button>
    {/if}
    {#if allowed && !item.retired_at}
      <button
        type="button"
        class="button button-danger button-sm"
        disabled={stale || !!retiringKey}
        aria-busy={retiringKey === item.id}
        onclick={() => onRetire(item)}
      >
        {retiringKey === item.id ? 'Retiring…' : 'Retire tree'}
      </button>
    {/if}
  {/snippet}
  <ResourceCard
    title={item.conversation}
    actions={onShowAttempts || (allowed && !item.retired_at)
      ? actions
      : undefined}
  >
    <div class="badges">
      <StatusBadge
        label={item.retired_at ? 'Retired' : 'Active pin'}
        tone={item.retired_at ? 'neutral' : 'success'}
      />
    </div>
    <dl class="detail-list">
      <dt>Route & key</dt>
      <dd>
        {route ? `/code/${route.slug}` : shortId(item.route_id)} · {keyName ??
          shortId(item.api_key_id)}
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
        <code title={item.id}>{shortId(item.id)}</code>
        <CopyButton
          value={item.id}
          label="Copy"
          ariaLabel="Copy binding ID"
          class="button button-quiet button-sm"
        />
      </dd>
      <dt>Root ID</dt>
      <dd class="id-cell">
        <code title={item.root_id}>{shortId(item.root_id)}</code>
        <CopyButton
          value={item.root_id}
          label="Copy"
          ariaLabel="Copy root ID"
          class="button button-quiet button-sm"
        />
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
