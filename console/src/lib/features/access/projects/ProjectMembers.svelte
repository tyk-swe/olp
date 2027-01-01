<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Button from '#lib/components/Button.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { emptyCursorHistory } from '#lib/listing/pagination.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { errorMessage, isEtagMismatch } from '#lib/management/http.js';
  import { putProjectMember, removeProjectMember, type ProjectRole } from './api';
  import {
    listProjectMemberPage,
    type Project,
    type ProjectMember,
    projectKeys,
    projectQueries
  } from '#lib/domain/projects/api.js';
  import { userQueries } from '#lib/domain/users/api.js';

  let { project }: { project: Project } = $props();

  const queryClient = useQueryClient();
  const action = useAction();
  const pagination = $state(emptyCursorHistory());
  const members = createQuery(() => ({
    queryKey: projectKeys.members(project.id, pagination.cursor),
    queryFn: ({ signal }) => listProjectMemberPage(project.id, pagination.cursor, signal),
    placeholderData: keepPreviousData
  }));
  const membersEmpty = $derived(members.data?.items.length === 0 && pagination.history.length === 0);
  const locked = $derived(action.busy || members.isPlaceholderData);
  const allMembers = createQuery(() => projectQueries.allMembers(project.id));
  const users = createQuery(userQueries.all);
  const candidatesError = $derived.by(() => {
    const membersFailed = allMembers.isError;
    const usersFailed = users.isError;
    if (membersFailed) return allMembers;
    if (usersFailed) return users;
    return null;
  });
  const candidatesLoading = $derived.by(() => {
    const membersPending = allMembers.isPending;
    const usersPending = users.isPending;
    return !candidatesError && (membersPending || usersPending);
  });
  const candidatesReady = $derived.by(() => {
    const hasMembers = Boolean(allMembers.data);
    const hasUsers = Boolean(users.data);
    return hasMembers && hasUsers && !candidatesError;
  });
  const candidatesFetching = $derived.by(() => {
    const membersFetching = allMembers.isError && allMembers.isFetching;
    const usersFetching = users.isError && users.isFetching;
    return membersFetching || usersFetching;
  });
  const memberIds = $derived(new Set((allMembers.data ?? []).map((member) => member.user_id)));
  const candidates = $derived(candidatesReady ? (users.data ?? []).filter((user) => !memberIds.has(user.id)) : []);
  const candidatePlaceholder = $derived(
    candidatesError
      ? 'People unavailable'
      : candidatesLoading
        ? 'Loading people…'
        : candidates.length
          ? 'Choose someone'
          : 'Everyone is already a member'
  );

  let addUserId = $state('');
  let addRole = $state<ProjectRole>('viewer');

  const ROLE_LABELS: Record<ProjectRole, string> = { manager: 'Manager', viewer: 'Viewer' };

  async function retryCandidates() {
    await Promise.all([
      allMembers.isError ? allMembers.refetch() : undefined,
      users.isError ? users.refetch() : undefined
    ]);
  }

  function run(key: string, send: () => Promise<unknown>, done: string): Promise<boolean> {
    return action.run(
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
    if (action.busy || !candidatesReady || !addUserId || memberIds.has(addUserId)) return;
    if (await run('add', () => putProjectMember(project, addUserId, addRole), 'Member added')) {
      addUserId = '';
    }
  }

  async function changeRole(member: ProjectMember, select: HTMLSelectElement) {
    const role = select.value as ProjectRole;
    if (role === member.project_role) return;
    if (!(await run(`role:${member.user_id}`, () => putProjectMember(project, member.user_id, role), 'Role updated'))) {
      select.value = member.project_role;
    }
  }

  async function remove(member: ProjectMember) {
    const confirmed = await confirmAction({
      title: `Remove ${member.display_name || member.email}?`,
      body: 'They will lose access to this project immediately.',
      confirmLabel: 'Remove member',
      danger: true
    });
    if (!confirmed) return;
    await run(`remove:${member.user_id}`, () => removeProjectMember(project, member.user_id), 'Member removed');
  }
</script>

<FormErrorSummary message={action.error} />

<QueryTable
  query={members}
  rows={members.data?.items}
  key={(member) => member.user_id}
  label="Project members"
  loading="Loading members…"
  errorTitle="Members didn’t load"
  retryLabel="Try again"
  busy={members.isPlaceholderData}
  emptyWhen={membersEmpty}
  emptyTitle="No members yet"
  emptyText="Add team members below to grant viewer or manager access to this project."
  columns={['Name', 'Email', 'Role', { label: 'Actions', hidden: true }]}
  pages={membersEmpty ? undefined : { state: pagination, next: members.data?.nextCursor, label: 'Member pages' }}
>
  {#snippet row(member)}
    <td>{member.display_name}</td>
    <td>{member.email}</td>
    <td>
      <SelectField
        inline
        label="Role for {member.email}"
        value={member.project_role}
        disabled={locked}
        options={ROLE_LABELS}
        onchange={(event) => changeRole(member, event.currentTarget)}
      />
    </td>
    <td class="row-actions">
      <Button
        variant="danger"
        small
        disabled={locked}
        busy={action.key === `remove:${member.user_id}`}
        srContext={member.email}
        onclick={() => remove(member)}
      >
        {action.key === `remove:${member.user_id}` ? 'Removing…' : 'Remove'}
      </Button>
    </td>
  {/snippet}
</QueryTable>

{#if candidatesError}
  <QueryError
    query={{ isError: true, error: candidatesError.error, isFetching: candidatesFetching, refetch: retryCandidates }}
    title="People didn’t load"
    onRetry={retryCandidates}
  />
{/if}

<form class="filter-bar add" aria-label="Add a member" onsubmit={add}>
  <SelectField
    label="Person"
    bind:value={addUserId}
    disabled={action.busy || !candidatesReady}
    required
    options={[
      { value: '', label: candidatePlaceholder, disabled: true },
      ...candidates.map((candidate) => ({ value: candidate.id, label: candidate.display_name || candidate.email }))
    ]}
  />
  <SelectField
    label="Role"
    bind:value={addRole}
    disabled={action.busy}
    options={Object.entries(ROLE_LABELS)
      .toReversed()
      .map(([value, label]) => ({ value, label }))}
  />
  <Button type="submit" disabled={action.busy || !candidatesReady || !addUserId} busy={action.key === 'add'}>
    {action.key === 'add' ? 'Adding…' : 'Add member'}
  </Button>
</form>

<style>
  .add {
    margin-top: 0;
  }

  .add :global(.form-field) {
    min-width: min(14rem, 100%);
  }
</style>
