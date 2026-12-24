<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Button from '#lib/components/Button.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import QueryView from '#lib/components/QueryView.svelte';
  import { errorMessage } from '#lib/management/http.js';
  import { profileKeys } from '#lib/domain/profile/api.js';

  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import { useEndSession } from '#lib/features/identity/sessions/endSession.svelte.js';
  import { listSessionPage } from '#lib/features/identity/sessions/api.js';
  import { cursorPaginationProps, emptyCursorHistory } from '#lib/listing/pagination.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import { formatDate } from '#lib/format.js';

  const pagination = $state(emptyCursorHistory());

  const sessions = createQuery(() => ({
    queryKey: profileKeys.sessions(pagination.cursor),
    queryFn: ({ signal }) => listSessionPage(undefined, pagination.cursor, signal),
    placeholderData: keepPreviousData
  }));
  const nextCursor = $derived(sessions.isPlaceholderData ? undefined : sessions.data?.nextCursor);

  const ending = useEndSession(async (active) => {
    if (!active()) return;
    notify('Session revoked.');
    await sessions.refetch();
  });
</script>

<section class="section" aria-labelledby="sessions-title">
  <div class="section-heading">
    <h2 id="sessions-title">Active sessions</h2>
    <Button small onclick={() => sessions.refetch()} busy={sessions.isFetching}>Refresh</Button>
  </div>

  <FormErrorSummary message={ending.error} />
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
              {#if session.current}<StatusBadge tone="success" label="This device" />{/if}
            </div>
            <p>
              Last verified {formatDate(session.last_seen_at)} · Expires
              {formatDate(session.expires_at)}
            </p>
            <small>
              {session.browser_hint || 'Unknown browser'} · Created {formatDate(session.created_at)}
            </small>
          </div>
          <Button
            small
            busy={ending.key === session.id}
            onclick={() => ending.end(session)}
            disabled={ending.busy || sessions.isPlaceholderData}
          >
            {ending.key === session.id ? 'Revoking…' : session.current ? 'Sign out' : 'Revoke'}
          </Button>
        </li>
      {/each}
    </ul>
    {#if pagination.history.length > 0 || nextCursor}
      <CursorPagination {...cursorPaginationProps(pagination, nextCursor)} label="Session pages" />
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
