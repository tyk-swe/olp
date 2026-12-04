<script lang="ts">
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { userKeys } from '#lib/domain/users/userKeys.js';

  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { logout } from '#lib/session/api.js';
  import {
    listSessionPage,
    revokeSession
  } from '#lib/features/identity/sessions/api.js';
  import { authLifecycle } from '#lib/session/lifecycle.js';
  import { holds } from '#lib/session/authorization.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    cursorPaginationProps,
    emptyCursorHistory,
    resetCursor
  } from '#lib/listing/pagination.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import { formatDate } from '#lib/format.js';
  import { userQueries } from '#lib/domain/users/queries.js';

  const access = useRole();
  const canManage = $derived(holds(access.user, 'manage_sessions'));
  let selectedUser = $state('');
  const pagination = $state(emptyCursorHistory());
  const revoke = useAction();
  const exit = useAction(undefined, 'authentication');

  const users = createQuery(() => ({
    ...userQueries.all(),
    // Only the member filter needs the roster, and only managers see it.
    enabled: canManage
  }));
  const sessions = createQuery(() => ({
    queryKey: userKeys.sessions(selectedUser, pagination.cursor),
    queryFn: ({ signal }) =>
      listSessionPage(selectedUser || undefined, pagination.cursor, signal),
    placeholderData: keepPreviousData
  }));

  // Resetting inside the change handler keeps the cursor and the member in one
  // render, so the query never fires with a cursor from the previous member.
  function selectMember(value: string) {
    if (value === selectedUser) return;
    selectedUser = value;
    resetCursor(pagination);
  }

  async function removeSession(id: string, current: boolean) {
    if (
      !(await confirmAction({
        title: current ? 'Sign out here?' : 'Sign out that session?',
        body: current
          ? 'You’ll go back to the sign-in page.'
          : 'Whoever is using it is signed out right away.',
        confirmLabel: 'Sign out',
        danger: true
      }))
    )
      return;
    if (current) {
      await exit.run(
        () => authLifecycle.endCurrentSession((signal) => logout(signal)),
        undefined,
        { key: id }
      );
      return;
    }
    await revoke.run(
      () => revokeSession(id),
      async (_value, active) => {
        await sessions.refetch();
        if (active()) notify('Session revoked.');
      },
      { key: id, fallback: 'The session could not be revoked.' }
    );
  }
</script>

<div class="toolbar">
  <p class="lede">Browsers and devices that are signed in right now.</p>
  {#if canManage}
    <label class="form-field">
      <span>Member</span>
      <select
        value={selectedUser}
        onchange={(event) => selectMember(event.currentTarget.value)}
      >
        <option value="">My sessions</option>
        {#each users.data ?? [] as user (user.id)}<option value={user.id}>
            {user.display_name}
          </option>{/each}
      </select>
    </label>
  {/if}
</div>

{#if revoke.error || exit.error}<div class="problem">
    <Callout tone="danger">{revoke.error || exit.error}</Callout>
  </div>{/if}

<QueryView
  query={sessions}
  loading="Loading sessions…"
  emptyWhen={!sessions.data?.items.length && pagination.history.length === 0}
  updating={sessions.isPlaceholderData}
>
  {#snippet empty()}
    <EmptyState title="No active sessions">
      No one matching this view is signed in.
    </EmptyState>
  {/snippet}
  <ScrollTable label="Sessions" busy={sessions.isPlaceholderData}>
    <table class="data-table">
      <thead>
        <tr>
          <th>Browser or device</th><th>Status</th><th>Created</th><th>
            Last verified
          </th><th>Expires</th><th><span class="sr-only">Actions</span></th>
        </tr>
      </thead>
      <tbody>
        {#each sessions.data?.items ?? [] as session (session.id)}
          <tr>
            <td>{session.browser_hint || 'Unknown browser'}</td><td>
              <StatusBadge
                label={session.current ? 'Current' : 'Active'}
                tone={session.current ? 'success' : 'neutral'}
              />
            </td>
            <td>{formatDate(session.created_at)}</td><td>
              {formatDate(session.last_seen_at)}
            </td><td>{formatDate(session.expires_at)}</td>
            <td class="row-actions">
              {#if canManage || session.current}<button
                  class="button button-danger button-sm"
                  type="button"
                  onclick={() => removeSession(session.id, session.current)}
                  disabled={revoke.busy ||
                    exit.busy ||
                    sessions.isPlaceholderData}
                  aria-busy={revoke.key === session.id ||
                    exit.key === session.id}
                >
                  {session.current
                    ? exit.key === session.id
                      ? 'Signing out…'
                      : 'Sign out'
                    : revoke.key === session.id
                      ? 'Revoking…'
                      : 'Revoke'}
                </button>{/if}
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </ScrollTable>
  <CursorPagination
    {...cursorPaginationProps(
      pagination,
      sessions.isPlaceholderData ? null : sessions.data?.nextCursor
    )}
    label="Session pages"
  />
</QueryView>

<style>
  .problem {
    margin-top: var(--space);
  }

  .row-actions {
    text-align: right;
  }
</style>
