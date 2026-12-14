<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { CursorPage } from '#lib/management/http.js';
  import type { CursorHistory } from '#lib/listing/pagination.js';
  import type { CodeAccount } from '#lib/features/code-mode/api.js';
  import AccountDrainControl from './AccountDrainControl.svelte';
  import { isRunnerAccount, shortId, type CodeDirectory } from '#lib/features/code-mode/inventory.js';
  import {
    accountStatusBadge,
    adapterLabel,
    allowanceShortSummary,
    runnerSummary
  } from '#lib/features/code-mode/presentation.js';

  let {
    query,
    paging,
    directory,
    allowed,
    busy,
    onCreate,
    onEdit,
    onInspect
  }: {
    query: CreateQueryResult<CursorPage<CodeAccount>>;
    paging: CursorHistory;
    directory: CodeDirectory;
    allowed: boolean;
    busy: boolean;
    onCreate: () => void;
    onEdit: (account: CodeAccount) => void;
    onInspect: (account: CodeAccount) => void;
  } = $props();
</script>

{#snippet emptyAction()}
  {#if allowed}<Button variant="primary" onclick={onCreate}>Create account</Button>{/if}
{/snippet}

<QueryTable
  {query}
  rows={query.data?.items}
  key={(account) => account.id}
  label="Subscription accounts table"
  loading="Loading accounts…"
  columns={['Account', 'Adapter', 'Status', 'Health & allowance', 'Models', { label: 'Actions', hidden: true }]}
  emptyTitle="No accounts in this project"
  {emptyAction}
  {busy}
  updating={query.isPlaceholderData}
  pages={{ state: paging, next: query.data?.nextCursor, label: 'accounts pages', always: true }}
>
  {#snippet row(account)}
    {@const status = accountStatusBadge(account)}
    <td>
      <strong>{account.name}</strong>
      {#if account.runner}
        <br />
        <small class="muted">{runnerSummary(account.runner)}</small>
      {:else if !isRunnerAccount(account)}
        <br />
        <small class="muted">{directory.providers.get(account.provider_id) ?? shortId(account.provider_id)}</small>
      {/if}
    </td>
    <td><span class="badge">{adapterLabel(account.adapter)}</span></td>
    <td><StatusBadge label={status.label} tone={status.tone} /></td>
    <td>
      <span>{allowanceShortSummary(account)}</span>
      {#if account.remaining_pins > 0}
        <br />
        <small class="muted">
          {account.remaining_pins} active
          {account.remaining_pins === 1 ? 'pin' : 'pins'}
        </small>
      {/if}
    </td>
    <td>
      <div class="models">
        {#each account.models.slice(0, 3) as model (model)}
          <code class="model-pill">{model}</code>
        {/each}
        {#if account.models.length > 3}
          <span class="muted">+{account.models.length - 3} more</span>
        {/if}
      </div>
    </td>
    <td>
      <div class="row-actions">
        {#if allowed}
          {#if !isRunnerAccount(account)}
            <Button small disabled={busy} onclick={() => onEdit(account)}>Edit</Button>
          {/if}
          {#if account.runner?.placement !== 'paired' || account.runner.owned}
            <AccountDrainControl {account} disabled={busy} />
          {/if}
        {/if}
        <Button variant="quiet" small onclick={() => onInspect(account)}>Details</Button>
      </div>
    </td>
  {/snippet}
</QueryTable>

<style>
  .models {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.35rem;
  }

  .model-pill {
    padding: 0.1rem 0.45rem;
    border-radius: var(--radius-field);
    background: var(--surface-hover);
    font-size: var(--text-caption);
  }

  .row-actions {
    display: flex;
    flex-wrap: wrap;
    justify-content: flex-end;
    gap: 0.375rem;
  }

  .muted {
    font-size: var(--text-caption);
  }
</style>
