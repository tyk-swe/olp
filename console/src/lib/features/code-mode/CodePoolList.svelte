<script lang="ts">
  import type { CodePool } from '#lib/features/code-mode/api.js';
  import ResourceCard from './ResourceCard.svelte';
  import { poolKindLabels } from './presentation';

  let {
    items,
    allowed,
    busy,
    onEdit
  }: {
    items: CodePool[];
    allowed: boolean;
    busy: boolean;
    onEdit: (pool: CodePool) => void;
  } = $props();
</script>

{#each items as pool (pool.id)}
  {#snippet actions()}
    <button
      class="button button-secondary button-sm"
      type="button"
      disabled={busy}
      onclick={() => onEdit(pool)}
    >
      Edit pool
    </button>
  {/snippet}
  <ResourceCard title={pool.name} actions={allowed ? actions : undefined}>
    <dl class="detail-list">
      <dt>Pool</dt>
      <dd>{pool.id} · {poolKindLabels[pool.kind]}</dd>
      <dt>Owner</dt>
      <dd>{pool.owner_user_id ?? 'Shared project pool'}</dd>
      <dt>Assigned accounts</dt>
      <dd>{pool.account_ids.join(', ') || 'None'}</dd>
      <dt>Explicit key permissions</dt>
      <dd>
        {pool.api_key_ids.join(', ') || 'None, so no key can use this pool'}
      </dd>
    </dl>
  </ResourceCard>
{/each}
