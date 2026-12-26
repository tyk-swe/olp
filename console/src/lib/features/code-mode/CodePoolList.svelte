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
    onCreate?: () => void;
    onEdit: (pool: CodePool) => void;
  } = $props();
</script>

{#snippet emptyAction()}
  {#if allowed && onCreate && !paging.cursor}
    <Button variant="primary" onclick={onCreate}>Create pool</Button>
  {/if}
{/snippet}

<QueryTable
  {query}
  rows={query.data?.items}
  key={(pool) => pool.id}
  label="Account pools table"
  loading="Loading pools…"
  columns={['Pool', 'Access', 'Accounts', 'Authorized keys', { label: 'Actions', hidden: true }]}
  emptyTitle="No pools in this project"
  emptyText="Group subscription accounts and authorized API keys into pools for Code Mode routes."
  {emptyAction}
  {busy}
  updating={query.isPlaceholderData}
  pages={paging.cursor || query.data?.nextCursor
    ? { state: paging, next: query.data?.nextCursor, label: 'pools pages' }
    : undefined}
>
  {#snippet row(pool)}
    {@const ownerEmail = pool.owner_user_id ? directory.members.get(pool.owner_user_id) : undefined}
    <td><strong>{pool.name}</strong></td>
    <td>
      <StatusBadge label={poolKindLabels[pool.kind]} />
      {#if pool.owner_user_id}
        <small>{ownerEmail ?? shortId(pool.owner_user_id)}</small>
      {/if}
    </td>
    <td>
      {#if pool.account_ids.length}
        <details>
          <summary>{pool.account_ids.length} {pool.account_ids.length === 1 ? 'account' : 'accounts'}</summary>
          {#each pool.account_ids as id (id)}
            {@const account = directory.accounts.get(id)}
            {@const weight = pool.account_weights?.[id]}
            <div>
              {account ? account.name : shortId(id)}
              {#if weight && weight !== 1}
                ×{weight}{/if}
              {#if account?.adapter}<small>{adapterLabel(account.adapter)}</small>{/if}
            </div>
          {/each}
        </details>
      {:else}
        <span class="muted">No accounts assigned</span>
      {/if}
    </td>
    <td>
      {#if pool.api_key_ids.length}
        <details>
          <summary>{pool.api_key_ids.length} {pool.api_key_ids.length === 1 ? 'key' : 'keys'}</summary>
          {#each pool.api_key_ids as id (id)}
            <div>{directory.keys.get(id) ?? shortId(id)}</div>
          {/each}
        </details>
      {:else}
        <StatusBadge label="No keys assigned" tone="warning" />
      {/if}
    </td>
    <td>
      {#if allowed}
        <div class="row-actions">
          <Button small disabled={busy} busy={false} srContext={pool.name} onclick={() => onEdit(pool)}>Edit</Button>
        </div>
      {/if}
    </td>
  {/snippet}
</QueryTable>
