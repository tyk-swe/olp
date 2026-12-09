<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { personOptions } from '#lib/domain/users/personOptions.js';
  import { stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import type { components } from '#lib/management/schema.js';

  type Role = components['schemas']['PutProjectMemberRequest']['role'];
  type Row = { user_id: string; email: string; role: Role; detail: string };

  let {
    members,
    rows,
    editable,
    busy,
    loadingLabel,
    emptyText,
    removeLabel,
    submitLabel,
    onRemove,
    onAdd
  }: {
    members: { isPending: boolean; isError: boolean; error: unknown };
    rows: readonly Row[] | undefined;
    editable: boolean;
    busy: boolean;
    loadingLabel: string;
    emptyText: string;
    removeLabel: (row: Row) => string;
    submitLabel: string;
    onRemove: (row: Row) => void;
    onAdd: (userId: string, role: Role) => Promise<boolean>;
  } = $props();

  let userId = $state('');
  let role = $state<Role>('viewer');
  const roleLabels: Record<Role, string> = { viewer: 'Viewer', manager: 'Manager' };

  async function add(event: SubmitEvent) {
    event.preventDefault();
    if (await onAdd(userId.trim(), role)) userId = '';
  }
</script>

{#if members.isError}<Callout tone="danger">{errorMessage(members.error)}</Callout>{/if}
{#if members.isPending}<Skeleton label={loadingLabel} rows={2} />
{:else if rows?.length}
  <ul>
    {#each rows as row (row.user_id)}
      <li>
        <span>
          <strong>{row.email}</strong>
          <small>{stateTitle(row.role)}{row.detail}</small>
        </span>
        {#if editable}<Button
            variant="danger"
            small
            aria-label={removeLabel(row)}
            disabled={busy}
            onclick={() => onRemove(row)}
          >
            Remove
          </Button>{/if}
      </li>
    {/each}
  </ul>
{:else if !members.isError}<p class="section-help">{emptyText}</p>{/if}
{#if editable}<form class="filter-bar" onsubmit={add}>
    <FormField label="Person">
      {#snippet control(attributes)}
        <EntityPicker
          {...attributes}
          source={personOptions}
          required
          bind:value={userId}
          emptyLabel="Choose someone"
          disabled={busy}
        />
      {/snippet}
    </FormField>
    <SelectField label="Role" bind:value={role} disabled={busy} options={roleLabels} />
    <Button type="submit" disabled={busy}>{submitLabel}</Button>
  </form>{/if}

<style>
  ul {
    margin: 0;
    padding: 0;
    list-style: none;
  }

  li {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space);
    padding-block: var(--space-tight);
    border-bottom: 1px solid var(--border-hairline);
  }

  li span {
    display: grid;
    min-width: 0;
    overflow-wrap: anywhere;
  }

  li small {
    color: var(--foreground-muted);
  }

  .filter-bar {
    margin-top: 0;
  }
</style>
