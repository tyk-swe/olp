<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { Policy } from './api';

  let {
    query,
    canEdit,
    canRetire,
    canTry = false,
    onEdit,
    onUseTemplate,
    onTry,
    onRetire,
    onRetired
  }: {
    query: CreateQueryResult<{ items: Policy[] }>;
    canEdit: boolean;
    canRetire: boolean;
    canTry?: boolean;
    onEdit: (value: Policy | null) => void;
    onUseTemplate?: () => void;
    onTry?: (value: Policy) => void;
    onRetire: (value: Policy, requestId: string) => Promise<unknown>;
    onRetired: (value: Policy) => Promise<void>;
  } = $props();
</script>

{#snippet emptyAction()}
  {#if canEdit}
    <Button variant="primary" onclick={() => onEdit(null)}>New policy</Button>
    {#if onUseTemplate}
      <Button onclick={onUseTemplate}>Use template</Button>
    {/if}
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
    <td>
      Rev {value.revision}
      <StatusBadge
        label={value.active_revision_id === value.revision_id ? 'Active' : 'Draft'}
        tone={value.active_revision_id === value.revision_id ? 'success' : 'warning'}
      />
    </td>
    <td>
      <div class="row-actions">
        {#if !value.retired_at && canTry && onTry}
          <Button small srContext={value.name} onclick={() => onTry(value)}>Try</Button>
        {/if}
        {#if !value.retired_at && canRetire}<ConfirmAction
            small
            danger
            label="Retire policy"
            description={`Retire ${value.name}`}
            identity={`${value.policy_id}:${value.etag}`}
            run={(requestId) => onRetire(value, requestId)}
            done={() => onRetired(value)}
          />{/if}
      </div>
    </td>
  {/snippet}
</QueryTable>
