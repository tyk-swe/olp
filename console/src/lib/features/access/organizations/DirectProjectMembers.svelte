<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { personOptions } from '#lib/domain/users/personOptions.js';
  import { errorMessage } from '#lib/management/http.js';
  import { stateTitle } from '#lib/format.js';
  import type { projectMembers } from './api';

  type ProjectMember = Awaited<ReturnType<typeof projectMembers>>[number];

  let {
    members,
    editable,
    busy,
    onRemove,
    onAdd
  }: {
    members: {
      isPending: boolean;
      isError: boolean;
      error: unknown;
      data?: ProjectMember[];
    };
    editable: boolean;
    busy: boolean;
    onRemove: (member: ProjectMember) => void;
    onAdd: (
      userId: string,
      role: ProjectMember['project_role']
    ) => Promise<boolean>;
  } = $props();

  let projectUser = $state('');
  let projectRole = $state<ProjectMember['project_role']>('viewer');
  const roleLabels: Record<ProjectMember['project_role'], string> = {
    viewer: 'Viewer',
    manager: 'Manager'
  };

  async function add(event: SubmitEvent) {
    event.preventDefault();
    if (await onAdd(projectUser.trim(), projectRole)) projectUser = '';
  }
</script>

<h3>Direct project members</h3>
<p class="section-help">
  Organization memberships above apply in addition to this list.
</p>
{#if members.isError}<Callout tone="danger">
    {errorMessage(members.error)}
  </Callout>{/if}
{#if members.isPending}<Skeleton label="Loading project members…" rows={2} />
{:else if members.data?.length}
  <ul>
    {#each members.data as m (m.user_id)}
      <li>
        <span>
          <strong>{m.email}</strong>
          <small>{stateTitle(m.project_role)}</small>
        </span>
        {#if editable}<button
            class="button button-danger button-sm"
            type="button"
            aria-label="Remove project member {m.email}"
            disabled={busy}
            onclick={() => onRemove(m)}
          >
            Remove
          </button>{/if}
      </li>
    {/each}
  </ul>
{:else if !members.isError}<p class="section-help">
    No direct project members yet.
  </p>{/if}
{#if editable}<form class="filter-bar" onsubmit={add}>
    <label class="form-field">
      Person<EntityPicker
        id="organization-project-member"
        source={personOptions}
        required
        bind:value={projectUser}
        emptyLabel="Choose someone"
        disabled={busy}
      />
    </label><label class="form-field">
      Role<select bind:value={projectRole} disabled={busy}>
        {#each Object.entries(roleLabels) as [value, label] (value)}
          <option {value}>{label}</option>
        {/each}
      </select>
    </label><button class="button button-secondary" disabled={busy}>
      Add to project
    </button>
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
