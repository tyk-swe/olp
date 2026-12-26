<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { CursorPage } from '#lib/management/http.js';
  import type { CursorHistory } from '#lib/listing/pagination.js';
  import type { CodeBudget } from '#lib/features/code-mode/api.js';
  import { shortId, type CodeDirectory } from './inventory';
  import { tokenCount } from './presentation';

  let {
    query,
    paging,
    directory,
    allowed,
    busy,
    onCreate,
    onEdit
  }: {
    query: CreateQueryResult<CursorPage<CodeBudget>>;
    paging: CursorHistory;
    directory: CodeDirectory;
    allowed: boolean;
    busy: boolean;
    onCreate?: () => void;
    onEdit: (budget: CodeBudget) => void;
  } = $props();
</script>

{#snippet emptyAction()}
  {#if allowed && onCreate && !paging.cursor}
    <Button variant="primary" onclick={onCreate}>Create budget</Button>
  {/if}
{/snippet}

<QueryTable
  {query}
  rows={query.data?.items}
  key={(budget) => budget.id}
  label="Token budgets table"
  loading="Loading budgets…"
  columns={[
    'Scope',
    { label: 'Daily tokens (UTC)', num: true },
    { label: 'Monthly tokens (UTC)', num: true },
    'Status',
    { label: 'Actions', hidden: true }
  ]}
  emptyTitle="No budgets in this project"
  emptyText="Set daily or monthly token budgets to cap usage across routes and API keys."
  {emptyAction}
  {busy}
  updating={query.isPlaceholderData}
  pages={paging.cursor || query.data?.nextCursor
    ? { state: paging, next: query.data?.nextCursor, label: 'budgets pages' }
    : undefined}
>
  {#snippet row(budget)}
    {@const route = budget.route_id ? directory.routes.get(budget.route_id) : undefined}
    {@const keyName = budget.api_key_id ? directory.keys.get(budget.api_key_id) : undefined}
    <td>
      <strong>
        {budget.route_id ? (route ? `/code/${route.slug}` : shortId(budget.route_id)) : 'All project routes'}
      </strong>

      <small>{budget.api_key_id ? (keyName ?? shortId(budget.api_key_id)) : 'All project keys'}</small>
    </td>
    <td class="num">
      <span>Daily tokens (UTC) </span>{budget.daily_tokens == null ? 'No cap' : tokenCount(budget.daily_tokens)}
    </td>
    <td class="num">
      <span>Monthly tokens (UTC) </span>{budget.monthly_tokens == null ? 'No cap' : tokenCount(budget.monthly_tokens)}
    </td>
    <td>
      <StatusBadge label={budget.enabled ? 'Enabled' : 'Disabled'} tone={budget.enabled ? 'success' : 'neutral'} />
    </td>
    <td>
      {#if allowed}
        <div class="row-actions">
          <Button
            small
            disabled={busy}
            busy={false}
            srContext={budget.route_id
              ? route
                ? `/code/${route.slug}`
                : shortId(budget.route_id)
              : 'All project routes'}
            onclick={() => onEdit(budget)}
          >
            Edit
          </Button>
        </div>
      {/if}
    </td>
  {/snippet}
</QueryTable>

<style>
  .num span {
    display: none;
  }
  @media (max-width: 48rem) {
    .num {
      display: flex;
      justify-content: space-between;
    }
    .num span {
      display: inline;
      color: var(--foreground-muted);
    }
  }
</style>
