<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { Policy } from './api';

  let {
    query,
    canEdit,
    canRetire,
    onEdit,
    onRetire,
    onRetired
  }: {
    query: CreateQueryResult<{ items: Policy[] }>;
    canEdit: boolean;
    canRetire: boolean;
    onEdit: (value: Policy | null) => void;
    onRetire: (value: Policy, requestId: string) => Promise<unknown>;
    onRetired: (value: Policy) => Promise<void>;
  } = $props();
</script>

{#snippet emptyAction()}
  {#if canEdit}
    <Button variant="primary" onclick={() => onEdit(null)}>New policy</Button>
  {/if}
{/snippet}

<QueryTable
  {query}
  rows={query.data?.items}
  key={(value) => value.policy_id}
  label="Policies"
  loading="Loading policies…"
  errorTitle="Guardrails didn’t load"
  keepOnRefreshError
  emptyTitle="No policies yet"
  emptyText="Combine guardrail checks into a policy that can be attached to routes or projects."
  {emptyAction}
  columns={['Name', 'Revision', { label: 'Actions', hidden: true }]}
>
  {#snippet row(value)}
    <td>
      {#if canEdit}<button class="table-link" onclick={() => onEdit(value)}>{value.name}</button>{:else}
        {value.name}
      {/if}
    </td>
    <td>{value.revision}</td>
    <td>
      {#if !value.retired_at && canRetire}<ConfirmAction
          small
          danger
          label="Retire policy"
          description={`Retire ${value.name}`}
          identity={`${value.policy_id}:${value.etag}`}
          run={(requestId) => onRetire(value, requestId)}
          done={() => onRetired(value)}
        />{/if}
    </td>
  {/snippet}
</QueryTable>
