<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { CursorPage } from '#lib/management/http.js';
  import type { CursorHistory } from '#lib/listing/pagination.js';
  import type { CodePool } from '#lib/features/code-mode/api.js';
  import { shortId, type CodeDirectory } from './inventory';
  import { adapterLabel, poolKindLabels } from './presentation';

  let {
    query,
    paging,
    directory,
    allowed,
    busy,
    onCreate,
    onEdit
  }: {
    query: CreateQueryResult<CursorPage<CodePool>>;
    paging: CursorHistory;
    directory: CodeDirectory;
    allowed: boolean;
    busy: boolean;
    onCreate: () => void;
    onEdit: (pool: CodePool) => void;
  } = $props();
</script>

{#snippet emptyAction()}
  {#if allowed}<Button variant="primary" onclick={onCreate}>Create pool</Button>{/if}
{/snippet}

<QueryTable
  {query}
  rows={query.data?.items}
  key={(pool) => pool.id}
  label="Account pools table"
  loading="Loading pools…"
  columns={['Pool', 'Access', 'Accounts', 'Authorized keys', { label: 'Actions', hidden: true }]}
  emptyTitle="No pools in this project"
  {emptyAction}
  {busy}
  updating={query.isPlaceholderData}
  pages={{ state: paging, next: query.data?.nextCursor, label: 'pools pages', keepOnError: true }}
>
  {#snippet row(pool)}
    {@const ownerEmail = pool.owner_user_id ? directory.members.get(pool.owner_user_id) : undefined}
    <td><strong>{pool.name}</strong></td>
    <td>
      <span class="badge">{poolKindLabels[pool.kind]}</span>
      {#if pool.owner_user_id}
        <br />
        <small class="muted">{ownerEmail ?? shortId(pool.owner_user_id)}</small>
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
              {#if account?.adapter}<small class="muted">· {adapterLabel(account.adapter)}</small>{/if}
              {#if weight && weight !== 1}<small class="muted">×{weight}</small>{/if}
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
            <span class="tag">{directory.keys.get(id) ?? shortId(id)}</span>
          {/each}
        </div>
      {:else}
        <StatusBadge label="No keys assigned" tone="warning" />
      {/if}
    </td>
    <td>
      {#if allowed}
        <div class="row-actions"><Button small disabled={busy} onclick={() => onEdit(pool)}>Edit</Button></div>
      {/if}
    </td>
  {/snippet}
</QueryTable>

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
    font-size: var(--text-caption);
  }
</style>
