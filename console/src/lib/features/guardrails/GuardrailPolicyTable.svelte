<script lang="ts">
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import type { Policy } from './api';

  let {
    items,
    canEdit,
    canRetire,
    onEdit,
    onRetire,
    onRetired
  }: {
    items: Policy[];
    canEdit: boolean;
    canRetire: boolean;
    onEdit: (value: Policy | null) => void;
    onRetire: (value: Policy, requestId: string) => Promise<unknown>;
    onRetired: (value: Policy) => Promise<void>;
  } = $props();
</script>

{#if !items.length}<EmptyState title="No policies yet">
    Create a policy from one or more checks.
  </EmptyState>{:else}
  <ScrollTable label="Policies">
    <table class="data-table">
      <thead>
        <tr>
          <th scope="col">Name</th><th scope="col">Revision</th><th scope="col">
            <span class="sr-only">Actions</span>
          </th>
        </tr>
      </thead>
      <tbody>
        {#each items as value (value.policy_id)}<tr>
            <td>
              {#if canEdit}
                <button class="table-link" onclick={() => onEdit(value)}>
                  {value.name}
                </button>
              {:else}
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
          </tr>{/each}
      </tbody>
    </table>
  </ScrollTable>
{/if}
