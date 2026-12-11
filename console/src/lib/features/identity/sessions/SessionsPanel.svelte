<script lang="ts">
  import SelectField from '#lib/components/SelectField.svelte';
  import Button from '#lib/components/Button.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { userKeys } from '#lib/domain/users/userKeys.js';

  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { useEndSession } from '#lib/features/identity/sessions/endSession.svelte.js';
  import { listSessionPage } from '#lib/features/identity/sessions/api.js';
  import { holds } from '#lib/session/authorization.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import { formatDate } from '#lib/format.js';
  import { userQueries } from '#lib/domain/users/queries.js';

  const access = useRole();
  const canManage = $derived(holds(access.user, 'manage_sessions'));
  let selectedUser = $state('');
  const pagination = $state(emptyCursorHistory());

  const users = createQuery(() => ({
    ...userQueries.all(),
    // Only the member filter needs the roster, and only managers see it.
    enabled: canManage
  }));
  const sessions = createQuery(() => ({
    queryKey: userKeys.sessions(selectedUser, pagination.cursor),
    queryFn: ({ signal }) => listSessionPage(selectedUser || undefined, pagination.cursor, signal),
    placeholderData: keepPreviousData
  }));
  const sessionsEmpty = $derived(!sessions.data?.items.length && pagination.history.length === 0);

  // Resetting inside the change handler keeps the cursor and the member in one
  // render, so the query never fires with a cursor from the previous member.
  function selectMember(value: string) {
    if (value === selectedUser) return;
    selectedUser = value;
    resetCursor(pagination);
  }

  const ending = useEndSession(async (active) => {
    await sessions.refetch();
    if (active()) notify('Session revoked.');
  });
</script>

<div class="toolbar">
  <p class="lede">Browsers and devices that are signed in right now.</p>
  {#if canManage}
    <SelectField
      label="Member"
      value={selectedUser}
      onchange={(event) => selectMember(event.currentTarget.value)}
      placeholder="My sessions"
      options={(users.data ?? []).map((user) => ({ value: user.id, label: user.display_name }))}
    />
  {/if}
</div>

{#if ending.error}<div class="problem">
    <Callout tone="danger">{ending.error}</Callout>
  </div>{/if}

<QueryTable
  query={sessions}
  rows={sessions.data?.items}
  key={(session) => session.id}
  label="Sessions"
  loading="Loading sessions…"
  busy={sessions.isPlaceholderData}
  emptyWhen={sessionsEmpty}
  emptyTitle="No active sessions"
  emptyText="No one matching this view is signed in."
  columns={['Browser or device', 'Status', 'Created', 'Last verified', 'Expires', { label: 'Actions', hidden: true }]}
  pages={sessionsEmpty ? undefined : { state: pagination, next: sessions.data?.nextCursor, label: 'Session pages' }}
>
  {#snippet row(session)}
    <td>{session.browser_hint || 'Unknown browser'}</td>
    <td>
      <StatusBadge label={session.current ? 'Current' : 'Active'} tone={session.current ? 'success' : 'neutral'} />
    </td>
    <td>{formatDate(session.created_at)}</td>
    <td>{formatDate(session.last_seen_at)}</td>
    <td>{formatDate(session.expires_at)}</td>
    <td class="row-actions">
      {#if canManage || session.current}<Button
          variant="danger"
          small
          onclick={() => ending.end(session)}
          disabled={ending.busy || sessions.isPlaceholderData}
          aria-busy={ending.key === session.id}
        >
          {session.current
            ? ending.key === session.id
              ? 'Signing out…'
              : 'Sign out'
            : ending.key === session.id
              ? 'Revoking…'
              : 'Revoke'}
        </Button>{/if}
    </td>
  {/snippet}
</QueryTable>

<style>
  .problem {
    margin-top: var(--space);
  }

  .row-actions {
    text-align: right;
  }
</style>
