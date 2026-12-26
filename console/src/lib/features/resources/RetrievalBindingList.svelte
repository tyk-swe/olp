<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { RetrievalBinding } from './api';
  import { retrievalBackendLabels } from './retrievalBindingDraft';

  const {
    bindings,
    busy,
    canManage = false,
    edit
  }: {
    bindings: CreateQueryResult<RetrievalBinding[]>;
    busy: boolean;
    canManage?: boolean;
    edit: (id?: string) => void;
  } = $props();
</script>

<QueryTable
  query={bindings}
  rows={bindings.data}
  key={(item) => item.id}
  label="Cloud retrieval bindings"
  loading="Loading retrieval bindings…"
  columns={['Name', 'Backend', 'Route', 'Access', 'Actions']}
  caption="Cloud retrieval bindings"
  emptyTitle="No retrieval bindings"
  emptyText="Create a retrieval binding to connect a cloud knowledge base or vector store to a route."
  busy={false}
>
  {#snippet emptyAction()}
    {#if canManage}
      <Button variant="primary" busy={false} disabled={busy} onclick={() => edit()}>Add binding</Button>
    {/if}
  {/snippet}
  {#snippet row(item)}
    <td>{item.name}<small class="mono">{item.id}</small></td>
    <td>
      {retrievalBackendLabels[item.backend]}<small>
        {item.backend_resource}
      </small>
    </td>
    <td>{item.route}</td>
    <td>
      <StatusBadge label={item.enabled ? 'Enabled' : 'Disabled'} tone={item.enabled ? 'success' : 'neutral'} />
      <small>
        {item.key_grants.length}
        {item.key_grants.length === 1 ? 'grant' : 'grants'}
      </small>
    </td>
    <td>
      <Button busy={false} variant="quiet" small srContext={item.name} onclick={() => edit(item.id)} disabled={busy}>
        Inspect / edit
      </Button>
    </td>
  {/snippet}
</QueryTable>

<style>
  td small {
    display: block;
    color: var(--foreground-muted);
    overflow-wrap: anywhere;
  }
</style>
