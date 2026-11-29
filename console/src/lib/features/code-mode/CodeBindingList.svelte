<script lang="ts">
  import { formatDate } from '#lib/format.js';
  import ResourceCard from './ResourceCard.svelte';
  import type { CodeBinding } from '#lib/features/code-mode/api.js';

  let {
    items,
    allowed,
    retiringKey,
    stale,
    onRetire
  }: {
    items: CodeBinding[];
    allowed: boolean;
    retiringKey: string | null;
    stale: boolean;
    onRetire: (item: CodeBinding) => void;
  } = $props();
</script>

<p class="section-help">
  Each tree pins one account per model at first use, with at most one account of
  each subscription family, and its parents, children, resumes, reconnects and
  compaction stay there. Recovery changes the account only after proven
  nonexecution and safe continuation checks, revoked permissions still refuse
  access, and retiring a tree is permanent.
</p>
{#each items as item (item.id)}
  {#snippet actions()}
    <button
      type="button"
      class="button button-danger button-sm"
      disabled={stale || !!retiringKey}
      aria-busy={retiringKey === item.id}
      onclick={() => onRetire(item)}
    >
      {retiringKey === item.id ? 'Retiring…' : 'Retire entire tree'}
    </button>
  {/snippet}
  <ResourceCard
    title={item.retired_at ? 'Retired tree binding' : 'Pinned tree binding'}
    actions={allowed && !item.retired_at ? actions : undefined}
  >
    <dl class="detail-list">
      <dt>Conversation</dt>
      <dd>{item.conversation}</dd>
      <dt>Binding / root</dt>
      <dd>{item.id} / {item.root_id}</dd>
      <dt>Parent binding</dt>
      <dd>{item.parent_id ?? 'Root conversation'}</dd>
      <dt>First target</dt>
      <dd>
        {item.paid_provider_id
          ? 'Paid API ' + item.paid_provider_id + ' / ' + item.paid_slot_id
          : item.account_id + ' / ' + item.principal}
      </dd>
      <dt>Model pins</dt>
      <dd>
        {item.pins
          .map(
            (pin) => `${pin.model} -> ${pin.paid_provider_id ?? pin.account_id}`
          )
          .join(', ') || 'No model served yet'}
      </dd>
      <dt>Route / key</dt>
      <dd>{item.route_id} / {item.api_key_id}</dd>
      <dt>Created / retired</dt>
      <dd>
        {formatDate(item.created_at)} / {item.retired_at
          ? formatDate(item.retired_at)
          : 'Not retired'}
      </dd>
    </dl>
  </ResourceCard>
{/each}
