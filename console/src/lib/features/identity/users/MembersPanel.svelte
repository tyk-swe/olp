<script lang="ts">
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import type { User } from '#lib/domain/users/api.js';
  import { userQueries } from '#lib/domain/users/queries.js';
  import { userKeys } from '#lib/domain/users/userKeys.js';

  import { resolve } from '$app/paths';
  import {
    createQuery,
    keepPreviousData,
    useQueryClient
  } from '@tanstack/svelte-query';
  import { updateUser } from '#lib/features/identity/users/api.js';
  import type { CursorPage } from '#lib/management/http.js';
  import { errorMessage } from '#lib/management/http.js';
  import {
    cursorPaginationProps,
    emptyCursorHistory
  } from '#lib/listing/pagination.js';
  import { FIXED_ROLES } from '#lib/management/enums.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import Menu from '#lib/components/Menu.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import QueryView from '#lib/components/QueryView.svelte';
  import { formatDay } from '#lib/format.js';
  import { updateMembers } from './bulk';
  import MemberAccessDialog from './MemberAccessDialog.svelte';
  import { ROLE_DETAILS, SCOPE_DETAILS } from './roles';

  const queryClient = useQueryClient();
  const access = useRole();
  const viewer = $derived(access.user);
  const canManage = $derived(access.allows('PATCH /api/v1/users/{user_id}'));
  const pagination = $state(emptyCursorHistory());
  const write = useAction();
  let selected = $state<string[]>([]);
  let bulkAction = $state('deactivate');
  $effect(() => {
    void pagination.cursor;
    selected = [];
  });

  const users = createQuery(() => ({
    ...userQueries.page(pagination.cursor),
    placeholderData: keepPreviousData
  }));
  const locked = $derived(write.busy || users.isPlaceholderData);

  /** Role changes and deactivation update the user and revoke sessions. */
  async function refreshUserViews() {
    await queryClient.invalidateQueries({
      queryKey: userKeys.root
    });
  }

  function updateCachedUser(updated: User) {
    queryClient.setQueryData<CursorPage<User>>(
      userKeys.page(pagination.cursor),
      (current) =>
        current
          ? {
              ...current,
              items: current.items.map((item) =>
                item.id === updated.id ? updated : item
              )
            }
          : current
    );
  }

  let editing = $state<User | null>(null);

  async function saveAccess(
    user: User,
    patch: Pick<User, 'role' | 'access_scope'>
  ) {
    return write.run(
      () => updateUser(user, patch),
      async (updated) => {
        updateCachedUser(updated);
        await refreshUserViews();
        notify(
          `${updated.display_name} is now ${ROLE_DETAILS[updated.role].label.toLowerCase()} on ${SCOPE_DETAILS[updated.access_scope].label.toLowerCase()}`
        );
      },
      { key: `access-${user.id}` }
    );
  }

  async function applyBulk() {
    const members = (users.data?.items ?? []).filter(
      (user) => selected.includes(user.id) && user.id !== viewer?.id
    );
    if (!members.length || !canManage || locked) return;
    const role = bulkAction.startsWith('role:')
      ? (bulkAction.slice(5) as User['role'])
      : null;
    const confirmed = await confirmAction(
      role
        ? {
            title: `Make ${members.length} ${members.length === 1 ? 'person' : 'people'} ${ROLE_DETAILS[role].label.toLowerCase()}s?`,
            body: 'They’ll be signed out everywhere and pick up the new role when they sign in again.',
            confirmLabel: 'Change role'
          }
        : bulkAction === 'deactivate'
          ? {
              title: `Deactivate ${members.length} ${members.length === 1 ? 'person' : 'people'}?`,
              body: 'They’re signed out right away and can’t sign in. API keys they created keep working until you revoke them.',
              confirmLabel: 'Deactivate',
              danger: true
            }
          : {
              title: `Reactivate ${members.length} ${members.length === 1 ? 'person' : 'people'}?`,
              body: 'They’ll be able to sign in again with their current role.',
              confirmLabel: 'Reactivate'
            }
    );
    if (!confirmed) return;
    const patch = role ? { role } : { active: bulkAction === 'reactivate' };
    await write.run(
      () => updateMembers(members, patch),
      async (result) => {
        result.updated.forEach(updateCachedUser);
        selected = result.failed.map(({ user }) => user.id);
        await refreshUserViews();
        if (result.updated.length)
          notify(`Updated ${result.updated.length} of ${members.length}`);
        if (result.failed.length)
          write.check(
            formProblem(
              result.failed
                .map(({ user, message }) => `${user.display_name}: ${message}`)
                .join(' ')
            )
          );
      },
      { key: 'bulk' }
    );
  }

  async function changeActive(user: User) {
    if (locked) return;
    const active = !user.active;
    const confirmed = await confirmAction(
      active
        ? {
            title: `Reactivate ${user.display_name}?`,
            body: 'They’ll be able to sign in again with their current role.',
            confirmLabel: 'Reactivate'
          }
        : {
            title: `Deactivate ${user.display_name}?`,
            body: 'They’re signed out right away and can’t sign in. API keys they created keep working until you revoke them.',
            confirmLabel: 'Deactivate',
            danger: true
          }
    );
    if (!confirmed) return;

    await write.run(
      () => updateUser(user, { active }),
      async (updated) => {
        updateCachedUser(updated);
        await refreshUserViews();
        notify(
          active
            ? `${updated.display_name} can sign in again`
            : `Deactivated ${updated.display_name}`
        );
      },
      { key: `active-${user.id}` }
    );
  }
</script>

{#if !canManage}
  <ReadOnlyNote>
    Your role can see who has access but can’t change it.
  </ReadOnlyNote>
{/if}

{#if write.error}<Callout tone="danger">{write.error}</Callout>{/if}

<QueryView
  query={users}
  loading="Loading people…"
  errorTitle="People didn’t load"
  failure={errorMessage(users.error)}
  retryLabel="Try again"
  emptyWhen={!users.data?.items.length && pagination.history.length === 0}
  updating={users.isPlaceholderData}
>
  {#snippet empty()}
    <EmptyState title="No one here yet">
      Invite people from the Invitations tab.
    </EmptyState>
  {/snippet}
  {#if canManage && selected.length}<div
      class="bulk-actions"
      role="region"
      aria-label="Selected people"
    >
      <strong>{selected.length} selected</strong>
      <label>
        <span class="sr-only">Action for selected people</span><select
          bind:value={bulkAction}
          disabled={write.busy}
        >
          <option value="deactivate">Deactivate</option><option
            value="reactivate"
          >
            Reactivate
          </option>{#each FIXED_ROLES as role (role)}<option
              value={`role:${role}`}
            >
              Make {ROLE_DETAILS[role].label.toLowerCase()}
            </option>{/each}
        </select>
      </label>
      <button
        class="button button-primary"
        type="button"
        disabled={write.busy}
        onclick={applyBulk}
      >
        {write.key === 'bulk' ? 'Applying…' : 'Apply'}
      </button>
      <button
        class="button button-quiet"
        type="button"
        disabled={write.busy}
        onclick={() => (selected = [])}
      >
        Clear
      </button>
    </div>
  {/if}

  {#if users.data}
    <ScrollTable label="Members" busy={users.isPlaceholderData}>
      <table class="data-table">
        <thead>
          <tr>
            {#if canManage}<th class="check">
                <input
                  type="checkbox"
                  aria-label="Select everyone on this page"
                  disabled={locked}
                  checked={Boolean(
                    users.data.items.filter((user) => user.id !== viewer?.id)
                      .length
                  ) &&
                    users.data.items
                      .filter((user) => user.id !== viewer?.id)
                      .every((user) => selected.includes(user.id))}
                  onchange={(event) =>
                    (selected = event.currentTarget.checked
                      ? users.data.items
                          .filter((user) => user.id !== viewer?.id)
                          .map((user) => user.id)
                      : [])}
                />
              </th>
            {/if}
            <th>Name</th>
            <th>Role</th>
            <th>Status</th>
            <th>Joined</th>
            <th><span class="sr-only">Actions</span></th>
          </tr>
        </thead>
        <tbody>
          {#each users.data.items as user (user.id)}
            <tr>
              {#if canManage}<td class="check">
                  <input
                    type="checkbox"
                    aria-label={`Select ${user.display_name}`}
                    value={user.id}
                    bind:group={selected}
                    disabled={user.id === viewer?.id || locked}
                  />
                </td>{/if}
              <td>
                <strong>
                  {user.display_name}
                </strong>{#if user.id === viewer?.id}<span class="you">
                    You
                  </span>{/if}<br /><small class="muted">{user.email}</small>
              </td>
              <td>
                {ROLE_DETAILS[user.role].label}<br /><small class="muted">
                  {SCOPE_DETAILS[user.access_scope].label}
                </small>
              </td>
              <td>
                <StatusBadge
                  label={user.active ? 'Active' : 'Deactivated'}
                  tone={user.active ? 'success' : 'danger'}
                />
              </td>
              <td>{formatDay(user.created_at)}</td>
              <td class="row-actions">
                <Menu label={`Actions for ${user.display_name}`}>
                  {#if canManage && user.id !== viewer?.id}
                    {#if user.active}<button
                        type="button"
                        disabled={locked}
                        onclick={() => (editing = user)}
                      >
                        Change access
                      </button>{/if}
                    <button
                      type="button"
                      disabled={locked}
                      class:danger={user.active}
                      onclick={() => changeActive(user)}
                    >
                      {user.active ? 'Deactivate' : 'Reactivate'}
                    </button>
                    <hr />
                  {/if}
                  <a href={`${resolve('keys')}?created_by=${user.id}`}>
                    API keys they created
                  </a>
                </Menu>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </ScrollTable>
    <CursorPagination
      {...cursorPaginationProps(pagination, users.data.nextCursor)}
      hasPrevious={!locked && pagination.history.length > 0}
      hasNext={!locked && Boolean(users.data.nextCursor)}
      label="Member pages"
    />
  {/if}
</QueryView>

{#if editing}
  {@const user = editing}
  <MemberAccessDialog
    {user}
    onSave={(patch) => saveAccess(user, patch)}
    onClose={() => (editing = null)}
  />
{/if}

<style>
  .bulk-actions {
    position: sticky;
    z-index: 5;
    top: 4rem;
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-tight);
    margin-top: 1.5rem;
    padding: 0.5rem 1rem;
    border: 1px solid var(--border-strong);
    border-radius: var(--radius-card);
    background: var(--surface-raised);
  }

  .check {
    width: 2.5rem;
  }

  .you {
    margin-left: 0.5rem;
    color: var(--foreground-subtle);
    font-size: var(--text-caption);
  }

  .row-actions {
    text-align: right;
  }
</style>
