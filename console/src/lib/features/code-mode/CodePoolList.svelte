<script lang="ts">
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { CodePool } from '#lib/features/code-mode/api.js';
  import { shortId, type CodeDirectory } from './inventory';
  import { adapterLabel, poolKindLabels } from './presentation';

  let {
    items,
    directory,
    allowed,
    busy,
    onEdit
  }: {
    items: CodePool[];
    directory: CodeDirectory;
    allowed: boolean;
    busy: boolean;
    onEdit: (pool: CodePool) => void;
  } = $props();
</script>

<ScrollTable label="Account pools table" {busy}>
  <table class="data-table">
    <thead>
      <tr>
        <th>Pool</th>
        <th>Access</th>
        <th>Accounts</th>
        <th>Authorized keys</th>
        <th><span class="sr-only">Actions</span></th>
      </tr>
    </thead>
    <tbody>
      {#each items as pool (pool.id)}
        {@const ownerEmail = pool.owner_user_id
          ? directory.members.get(pool.owner_user_id)
          : undefined}
        <tr>
          <td><strong>{pool.name}</strong></td>
          <td>
            <span class="badge">{poolKindLabels[pool.kind]}</span>
            {#if pool.owner_user_id}
              <br />
              <small class="muted">
                {ownerEmail ?? shortId(pool.owner_user_id)}
              </small>
            {/if}
          </td>
          <td>
            {#if pool.account_ids.length}
              <div class="tags">
                {#each pool.account_ids as id (id)}
                  {@const account = directory.accounts.get(id)}
                  {@const weight = pool.account_weights?.[id]}
                  <span class="tag">
                    {account ? account.name : shortId(id)}
                    {#if account?.adapter}
                      <small class="muted">
                        · {adapterLabel(account.adapter)}
                      </small>
                    {/if}
                    {#if weight && weight !== 1}
                      <small class="muted">×{weight}</small>
                    {/if}
                  </span>
                {/each}
              </div>
            {:else}
              <span class="muted">No accounts assigned</span>
            {/if}
          </td>
          <td>
            {#if pool.api_key_ids.length}
              <div class="tags">
                {#each pool.api_key_ids as id (id)}
                  <span class="tag">
                    {directory.keys.get(id) ?? shortId(id)}
                  </span>
                {/each}
              </div>
            {:else}
              <StatusBadge label="No keys assigned" tone="warning" />
            {/if}
          </td>
          <td>
            {#if allowed}
              <div class="row-actions">
                <button
                  class="button button-secondary button-sm"
                  type="button"
                  disabled={busy}
                  onclick={() => onEdit(pool)}
                >
                  Edit
                </button>
              </div>
            {/if}
          </td>
        </tr>
      {/each}
    </tbody>
  </table>
</ScrollTable>

<style>
  .tags {
    display: flex;
    flex-wrap: wrap;
    gap: 0.35rem;
  }

  .tag {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    padding: 0.15rem 0.5rem;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-field);
    background: var(--surface-hover);
    font-size: var(--text-caption);
  }

  .row-actions {
    display: flex;
    justify-content: flex-end;
  }

  .muted {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
</style>
