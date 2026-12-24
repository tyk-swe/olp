<script lang="ts">
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { formatDate } from '#lib/format.js';
  import type { ApiKey } from '#lib/domain/api-keys/api.js';

  let { overlaps }: { overlaps: NonNullable<ApiKey['active_overlaps']> } = $props();
</script>

{#if overlaps.length}
  <section aria-labelledby="overlap-heading">
    <h2 id="overlap-heading">Overlapping secrets</h2>
    <p class="muted">Observations can lag or be incomplete.</p>
    <QueryTable
      emptyText="Previous secrets appear here during rotation overlap."
      rows={overlaps}
      key={(overlap) => overlap.lookup_id}
      label="Overlapping secrets"
      columns={['Previous lookup ID', 'Valid until', 'Last observed use']}
    >
      {#snippet row(overlap)}
        <td><code>{overlap.lookup_id}</code></td>
        <td>{formatDate(overlap.expires_at)}</td>
        <td>
          {#if overlap.last_observed_use}
            <time datetime={overlap.last_observed_use}>
              {formatDate(overlap.last_observed_use)}
            </time>
          {/if}
          {#if overlap.observation_status === 'degraded'}
            <div>
              <StatusBadge
                label={overlap.last_observed_use
                  ? 'May be stale (recording failed)'
                  : 'Observation unavailable (recording failed)'}
                tone="warning"
              />
            </div>
            {#if !overlap.last_observed_use}
              <small>The old secret may still be in use.</small>
            {/if}
          {:else if !overlap.last_observed_use}
            {overlap.observation_status === 'ok' ? 'No use observed' : 'Observation unavailable'}
          {/if}
        </td>
      {/snippet}
    </QueryTable>
  </section>
{/if}
