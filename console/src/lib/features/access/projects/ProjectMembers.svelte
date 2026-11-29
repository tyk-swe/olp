<script lang="ts">
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import {
    createQuery,
    keepPreviousData,
    useQueryClient
  } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import {
    cursorPaginationProps,
    emptyCursorHistory
  } from '#lib/listing/pagination.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { errorMessage, isEtagMismatch } from '#lib/management/http.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import {
    putProjectMember,
    removeProjectMember,
    type ProjectRole
  } from './api';
  import {
    listProjectMemberPage,
    type Project,
    type ProjectMember
  } from '#lib/domain/projects/api.js';
  import { projectKeys } from '#lib/domain/projects/projectKeys.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { userQueries } from '#lib/domain/users/queries.js';

  let { project }: { project: Project } = $props();

  const queryClient = useQueryClient();
  const action = useAction();
  const pagination = $state(emptyCursorHistory());
  const members = createQuery(() => ({
    queryKey: projectKeys.members(project.id, pagination.cursor),
    queryFn: ({ signal }) =>
      listProjectMemberPage(project.id, pagination.cursor, signal),
    placeholderData: keepPreviousData
  }));
  const locked = $derived(action.busy || members.isPlaceholderData);
  const allMembers = createQuery(() => projectQueries.allMembers(project.id));
  const users = createQuery(userQueries.all);
  const memberIds = $derived(
    new Set((allMembers.data ?? []).map((member) => member.user_id))
  );
  const candidates = $derived(
    allMembers.data
      ? (users.data ?? []).filter((user) => !memberIds.has(user.id))
      : []
  );

  let addUserId = $state('');
  let addRole = $state<ProjectRole>('viewer');

  const ROLE_LABELS: Record<ProjectRole, string> = {
    manager: 'Manager',
    viewer: 'Viewer'
  };

  async function run(key: string, send: () => Promise<unknown>, done: string) {
    await action.run(
      send,
      async () => {
        notify(done);
        await queryClient.invalidateQueries({ queryKey: projectKeys.root });
      },
      {
        key,
        failure: (cause) =>
          isEtagMismatch(cause)
            ? 'Someone else changed this project. Reload the page and try again.'
            : errorMessage(cause)
      }
    );
  }

  async function add(event: SubmitEvent) {
    event.preventDefault();
    if (action.busy || !addUserId || memberIds.has(addUserId)) return;
    await run(
      'add',
      () => putProjectMember(project, addUserId, addRole),
      'Member added'
    );
    addUserId = '';
  }

  async function changeRole(member: ProjectMember, select: HTMLSelectElement) {
    const role = select.value as ProjectRole;
    if (role === member.project_role) return;
    const confirmed = await confirmAction({
      title: `Make ${member.display_name || member.email} a ${ROLE_LABELS[role].toLowerCase()}?`,
      body:
        role === 'manager'
          ? 'Managers can change this project’s keys, routes and limits.'
          : 'Viewers can see this project but can’t change it.',
      confirmLabel: `Make ${ROLE_LABELS[role].toLowerCase()}`
    });
    if (!confirmed) {
      select.value = member.project_role;
      return;
    }
    await run(
      `role:${member.user_id}`,
      () => putProjectMember(project, member.user_id, role),
      'Role updated'
    );
  }

  async function remove(member: ProjectMember) {
    const confirmed = await confirmAction({
      title: `Remove ${member.display_name || member.email}?`,
      body: `They lose access to ${project.name} right away.`,
      confirmLabel: 'Remove',
      danger: true
    });
    if (!confirmed) return;
    await run(
      `remove:${member.user_id}`,
      () => removeProjectMember(project, member.user_id),
      'Member removed'
    );
  }
</script>

{#if action.error}<Callout tone="danger">{action.error}</Callout>{/if}

<QueryView
  query={members}
  loading="Loading members…"
  errorTitle="Members didn’t load"
  retryLabel="Try again"
  updating={members.isPlaceholderData}
  emptyWhen={members.data?.items.length === 0 &&
    pagination.history.length === 0}
>
  {#snippet empty()}
    <EmptyState title="No members yet">
      Add someone below to give them access to this project.
    </EmptyState>
  {/snippet}
  <ScrollTable label="Project members" busy={members.isPlaceholderData}>
    <table class="data-table">
      <thead>
        <tr>
          <th>Name</th><th>Email</th><th>Role</th><th>
            <span class="sr-only">Actions</span>
          </th>
        </tr>
      </thead>
      <tbody>
        {#each members.data?.items ?? [] as member (member.user_id)}
          <tr>
            <td>{member.display_name}</td>
            <td>{member.email}</td>
            <td>
              <select
                aria-label="Role for {member.email}"
                value={member.project_role}
                disabled={locked}
                onchange={(event) => changeRole(member, event.currentTarget)}
              >
                {#each Object.entries(ROLE_LABELS) as [value, label] (value)}
                  <option {value}>{label}</option>
                {/each}
              </select>
            </td>
            <td class="row-actions">
              <button
                class="button button-danger button-sm"
                type="button"
                disabled={locked}
                onclick={() => remove(member)}
              >
                {action.key === `remove:${member.user_id}`
                  ? 'Removing…'
                  : 'Remove'}
              </button>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </ScrollTable>
  <CursorPagination
    label="Member pages"
    {...cursorPaginationProps(
      pagination,
      members.isPlaceholderData ? null : members.data?.nextCursor
    )}
  />
</QueryView>

<form class="filter-bar add" aria-label="Add a member" onsubmit={add}>
  <div class="form-field">
    <label for="member-user">Person</label><select
      id="member-user"
      bind:value={addUserId}
      disabled={action.busy || !allMembers.data}
      required
    >
      <option value="" disabled>
        {candidates.length ? 'Choose someone' : 'Everyone is already a member'}
      </option>{#each candidates as candidate (candidate.id)}<option
          value={candidate.id}
        >
          {candidate.display_name || candidate.email}
        </option>{/each}
    </select>
  </div>
  <div class="form-field">
    <label for="member-role">Role</label><select
      id="member-role"
      bind:value={addRole}
      disabled={action.busy}
    >
      {#each Object.entries(ROLE_LABELS).toReversed() as [value, label] (value)}
        <option {value}>{label}</option>
      {/each}
    </select>
  </div>
  <button
    class="button button-secondary"
    type="submit"
    disabled={action.busy || !addUserId}
  >
    {action.key === 'add' ? 'Adding…' : 'Add member'}
  </button>
</form>

<style>
  .add {
    margin-top: 0;
  }

  .add .form-field {
    min-width: min(14rem, 100%);
  }
</style>
