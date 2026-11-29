<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { personOptions } from '#lib/domain/users/personOptions.js';
  import { errorMessage } from '#lib/management/http.js';
  import { stateLabel, stateTitle } from '#lib/format.js';
  import type { organizationMembers } from './api';

  type OrganizationMember = Awaited<
    ReturnType<typeof organizationMembers>
  >[number];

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
      data?: OrganizationMember[];
    };
    editable: boolean;
    busy: boolean;
    onRemove: (member: OrganizationMember) => void;
    onAdd: (
      userId: string,
      role: OrganizationMember['role']
    ) => Promise<boolean>;
  } = $props();

  let userId = $state('');
  let role = $state<OrganizationMember['role']>('viewer');
  const roleLabels: Record<OrganizationMember['role'], string> = {
    viewer: 'Viewer',
    manager: 'Manager'
  };

  async function add(event: SubmitEvent) {
    event.preventDefault();
    if (await onAdd(userId.trim(), role)) userId = '';
  }
</script>

<section class="card stack-card" aria-labelledby="organization-members">
  <h2 id="organization-members">Organization members</h2>
  <p class="section-help">
    Managers inherit management of every contained project. Direct project
    memberships remain independent. Only people who already have an account can
    be added.
  </p>
  {#if members.isError}<Callout tone="danger">
      {errorMessage(members.error)}
    </Callout>{/if}
  {#if members.isPending}<Skeleton label="Loading members…" rows={2} />
  {:else if members.data?.length}
    <ul>
      {#each members.data as m (m.user_id)}
        <li>
          <span>
            <strong>{m.email}</strong>
            <small>
              {stateTitle(m.role)} · installation {stateLabel(
                m.installation_role
              )}
            </small>
          </span>
          {#if editable}<button
              class="button button-danger button-sm"
              type="button"
              aria-label="Remove {m.email}"
              disabled={busy}
              onclick={() => onRemove(m)}
            >
              Remove
            </button>{/if}
        </li>
      {/each}
    </ul>
  {:else if !members.isError}<p class="section-help">
      No organization members yet.
    </p>{/if}
  {#if editable}<form class="filter-bar" onsubmit={add}>
      <label class="form-field">
        Person<EntityPicker
          id="organization-member"
          source={personOptions}
          required
          bind:value={userId}
          emptyLabel="Choose someone"
          disabled={busy}
        />
      </label><label class="form-field">
        Role<select bind:value={role} disabled={busy}>
          {#each Object.entries(roleLabels) as [value, label] (value)}
            <option {value}>{label}</option>
          {/each}
        </select>
      </label><button class="button button-secondary" disabled={busy}>
        Add to organization
      </button>
    </form>{/if}
</section>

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
