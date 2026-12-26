<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import TruncatedValue from '#lib/components/TruncatedValue.svelte';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { Definition } from '#lib/domain/guardrails/api.js';
  import { guardrailTypeLabel } from '#lib/domain/guardrails/labels.js';

  let {
    query,
    canCreate = false,
    canRetire,
    onEdit,
    onRetire,
    onRetired
  }: {
    query: CreateQueryResult<Definition[]>;
    canCreate?: boolean;
    canRetire: boolean;
    onEdit: (value: Definition | null) => void;
    onRetire: (value: Definition, requestId: string) => Promise<unknown>;
    onRetired: (value: Definition) => Promise<void>;
  } = $props();
</script>

{#snippet emptyAction()}
  {#if canCreate}
    <Button variant="primary" onclick={() => onEdit(null)}>New check</Button>
  {/if}
{/snippet}

<QueryTable
  {query}
  rows={query.data}
  key={(value) => value.id}
  label="Checks"
  loading="Loading checks…"
  errorTitle="Guardrails didn’t load"
  keepOnRefreshError
  emptyTitle="No checks yet"
  emptyText="Create a guardrail check to inspect or redact prompts and responses."
  {emptyAction}
  columns={['Name', 'Type', 'Revision', { label: 'Actions', hidden: true }]}
>
  {#snippet row(value)}
    <td><button class="table-link" onclick={() => onEdit(value)}>{value.name}</button></td>
    <td>
      <TruncatedValue value={value.type} display={guardrailTypeLabel(value.type)} label="Guardrail type" valueMono />
    </td>
    <td>
      {value.revision}
      <StatusBadge
        label={value.active_revision_id === value.revision_id ? 'Active' : 'Draft'}
        tone={value.active_revision_id === value.revision_id ? 'success' : 'warning'}
      />
    </td>
    <td>
      {#if !value.retired_at && canRetire}<ConfirmAction
          small
          danger
          label="Retire check"
          description={`Retire ${value.name}`}
          identity={`${value.id}:${value.etag}`}
          run={(requestId) => onRetire(value, requestId)}
          done={() => onRetired(value)}
        />{/if}
    </td>
  {/snippet}
</QueryTable>
