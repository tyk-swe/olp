<script lang="ts">
  import { resolve } from '$app/paths';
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
    canViewActivity,
    onCreate,
    onEdit,
    onInspect
  }: {
    query: CreateQueryResult<CursorPage<CodeAccount>>;
    paging: CursorHistory;
    directory: CodeDirectory;
    allowed: boolean;
    busy: boolean;
    canViewActivity: boolean;
    onCreate?: () => void;
    onEdit: (account: CodeAccount) => void;
    onInspect: (account: CodeAccount) => void;
  } = $props();
</script>

{#snippet emptyAction()}
  {#if allowed && onCreate && !paging.cursor}
    <Button variant="primary" onclick={onCreate}>Create account</Button>
  {/if}
{/snippet}

<QueryTable
  {query}
  rows={query.data?.items}
  key={(account) => account.id}
  label="Subscription accounts table"
  loading="Loading accounts…"
  columns={['Account', 'Status', 'Health & allowance', 'Models', { label: 'Actions', hidden: true }]}
  emptyTitle="No accounts in this project"
  emptyText="Connect a subscription account or plugin runner to supply models for Code Mode pools."
  {emptyAction}
  {busy}
  updating={query.isPlaceholderData}
  pages={paging.cursor || query.data?.nextCursor
    ? { state: paging, next: query.data?.nextCursor, label: 'accounts pages' }
    : undefined}
>
  {#snippet row(account)}
    {@const status = accountStatusBadge(account)}
    <td>
      <strong>{account.name}</strong>
      <small>{adapterLabel(account.adapter)}</small>
      {#if account.runner}
        <small>{runnerSummary(account.runner)}</small>
      {:else if !isRunnerAccount(account)}
        <small>{directory.providers.get(account.provider_id) ?? shortId(account.provider_id)}</small>
      {/if}
    </td>
    <td><StatusBadge label={status.label} tone={status.tone} /></td>
    <td>
      <span>{allowanceShortSummary(account)}</span>
      {#if account.remaining_pins > 0}
        <small>
          {account.remaining_pins} active
          {account.remaining_pins === 1 ? 'pin' : 'pins'}
        </small>
      {/if}
    </td>
    <td>
      {#if account.models.length > 1}
        <details>
          <summary>{account.models.length} models</summary>
          {#each account.models as model (model)}<div><code>{model}</code></div>{/each}
        </details>
      {:else}
        <code>{account.models[0] ?? 'None'}</code>
      {/if}
    </td>
    <td>
      <div class="row-actions">
        <Button small srContext={`for ${account.name}`} onclick={() => onInspect(account)}>Details</Button>
        {#if canViewActivity}
          <a
            class="button button-quiet button-sm"
            href={resolve(`code-mode/activity?project_id=${account.project_id}&account_id=${account.id}`)}
          >
            View activity <span class="sr-only">for {account.name}</span>
          </a>
        {/if}
        {#if allowed}
          {#if !isRunnerAccount(account)}
            <Button small disabled={busy} busy={false} srContext={account.name} onclick={() => onEdit(account)}>
              Edit
            </Button>
          {/if}
          {#if account.runner?.placement !== 'paired' || account.runner.owned}
            <AccountDrainControl {account} disabled={busy} />
          {/if}
        {/if}
      </div>
    </td>
  {/snippet}
</QueryTable>
