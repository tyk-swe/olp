<script lang="ts">
  import { notify } from '#lib/components/toasts.svelte.js';
  import QueryView from '#lib/components/QueryView.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import { confirmAction } from '#lib/components/confirm.js';
  import { profileKeys } from '#lib/domain/profile/profileKeys.js';

  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import { logout } from '#lib/session/api.js';
  import {
    listSessionPage,
    revokeSession
  } from '#lib/features/identity/sessions/api.js';
  import { authLifecycle } from '#lib/session/lifecycle.js';
  import {
    cursorPaginationProps,
    emptyCursorHistory
  } from '#lib/listing/pagination.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import { formatDate } from '#lib/format.js';

  const pagination = $state(emptyCursorHistory());
  const revoke = useAction();
  const exit = useAction(undefined, 'authentication');

  const sessions = createQuery(() => ({
    queryKey: profileKeys.sessions(pagination.cursor),
    queryFn: ({ signal }) =>
      listSessionPage(undefined, pagination.cursor, signal),
    placeholderData: keepPreviousData
  }));
  const nextCursor = $derived(
    sessions.isPlaceholderData ? undefined : sessions.data?.nextCursor
  );

  async function endSession(id: string, current: boolean) {
    if (revoke.busy || exit.busy) return;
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
        if (!active()) return;
        notify('Session revoked.');
        await sessions.refetch();
      },
      { key: id, fallback: 'The session could not be revoked.' }
    );
  }
</script>

<section class="section" aria-labelledby="sessions-title">
  <div class="section-heading">
    <div>
      <h2 id="sessions-title">Active sessions</h2>
      <p class="section-help">
        Review signed-in browsers and revoke anything you do not recognize.
      </p>
    </div>
    <button
      class="button button-secondary button-sm"
      type="button"
      onclick={() => sessions.refetch()}
      disabled={sessions.isFetching}
    >
      Refresh
    </button>
  </div>

  {#if revoke.error || exit.error}<div class="inline-problem" role="alert">
      {revoke.error || exit.error}
    </div>{/if}
  <QueryView
    query={sessions}
    loading="Loading sessions…"
    failure={errorMessage(sessions.error, 'Sessions are unavailable.')}
    retryLabel="Try again"
    updating={sessions.isPlaceholderData}
  >
    <ul class="card session-list" aria-busy={sessions.isPlaceholderData}>
      {#each sessions.data?.items ?? [] as session (session.id)}
        <li class="session-row">
          <div>
            <div class="session-heading">
              <strong>
                {session.current ? 'Current session' : 'Browser session'}
              </strong>
              {#if session.current}<span class="badge success">
                  This device
                </span>{/if}
            </div>
            <p>
              Last verified {formatDate(session.last_seen_at)} · Expires
              {formatDate(session.expires_at)}
            </p>
            <small>
              {session.browser_hint || 'Unknown browser'} · Created {formatDate(
                session.created_at
              )}
            </small>
          </div>
          <button
            class="button button-secondary button-sm"
            type="button"
            onclick={() => endSession(session.id, session.current)}
            disabled={revoke.busy || exit.busy || sessions.isPlaceholderData}
          >
            {revoke.key === session.id || exit.key === session.id
              ? 'Revoking…'
              : session.current
                ? 'Sign out'
                : 'Revoke'}
          </button>
        </li>
      {/each}
    </ul>
    {#if pagination.history.length > 0 || nextCursor}
      <CursorPagination
        {...cursorPaginationProps(pagination, nextCursor)}
        label="Session pages"
      />
    {/if}
  </QueryView>
</section>

<style>
  .session-list {
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .session-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space);
    padding: var(--pad-card);
  }

  .session-row + .session-row {
    border-top: 1px solid var(--border-hairline);
  }

  .session-row > div {
    min-width: 0;
  }

  .session-heading {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-tight);
  }

  .session-row p,
  .session-row small {
    display: block;
    margin: 0.25rem 0 0;
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
    overflow-wrap: anywhere;
  }

  @media (max-width: 40rem) {
    .session-row {
      flex-direction: column;
      align-items: stretch;
    }
  }
</style>
