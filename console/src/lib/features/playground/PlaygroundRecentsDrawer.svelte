<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import ConfirmDialog from '#lib/components/ConfirmDialog.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import type { PlaygroundHistoryState } from './playgroundHistory.svelte';
  import { sessionRouteSummary, type PlaygroundSavedSession } from './playgroundStorage';

  let {
    history,
    disabled = false,
    onClose
  }: { history: PlaygroundHistoryState; disabled?: boolean; onClose: () => void } = $props();

  let sessionListEl = $state<HTMLUListElement>();
  let newSessionBtnWrapEl = $state<HTMLDivElement>();
  let renamingSession = $state<PlaygroundSavedSession | null>(null);
  let renameDraft = $state('');
  let confirmClearOpen = $state(false);

  function formatTimestamp(ms: number): string {
    try {
      return new Intl.DateTimeFormat(undefined, {
        month: 'short',
        day: 'numeric',
        hour: '2-digit',
        minute: '2-digit'
      }).format(new Date(ms));
    } catch {
      return new Date(ms).toISOString().slice(0, 16).replace('T', ' ');
    }
  }

  function startRename(session: PlaygroundSavedSession) {
    renamingSession = session;
    renameDraft = session.title;
  }

  function submitRename(event: SubmitEvent, close: () => void) {
    event.preventDefault();
    if (!renamingSession) {
      close();
      return;
    }
    history.renameSession(renamingSession.id, renameDraft);
    renamingSession = null;
    renameDraft = '';
    close();
  }

  function handleResume(id: string) {
    history.resumeSession(id);
    onClose();
  }

  function handleNewSession() {
    history.startNewSession();
    onClose();
  }

  function handleDelete(id: string, index: number, origin?: Element | null) {
    if (renamingSession?.id === id) {
      renamingSession = null;
      renameDraft = '';
    }
    history.deleteSession(id);
    void focusAfterRemoval({
      index,
      origin,
      getItems: () => sessionListEl?.querySelectorAll<HTMLButtonElement>('[data-delete-session]'),
      fallback: () => newSessionBtnWrapEl?.querySelector<HTMLButtonElement>('button')
    });
  }
</script>

<FormDialog
  title="Recent sessions"
  description="Saved locally in this browser for your account. Up to 100 sessions are kept."
  placement="side"
  dismissOnBackdrop
  busy={false}
  dirty={false}
  {onClose}
>
  <div class="recents-drawer stack" data-testid="playground-recents-drawer">
    <div class="recents-toolbar">
      <div class="recents-toolbar-actions" bind:this={newSessionBtnWrapEl}>
        <Button small variant="primary" {disabled} onclick={handleNewSession}>
          <NavIcon name="plus" size={14} />
          New session
        </Button>
        <Button
          small
          variant="quiet"
          disabled={disabled || history.sessions.length === 0}
          onclick={() => (confirmClearOpen = true)}
        >
          Clear all
        </Button>
      </div>
      <InputField
        label="Search sessions"
        type="search"
        bind:value={history.searchQuery}
        placeholder="Filter by title, route, or message…"
      />
    </div>

    {#if history.storageNotice}
      <Callout tone="warning">
        {history.storageNotice}
        {#snippet actions()}
          <Button small variant="quiet" onclick={history.dismissStorageNotice}>Dismiss</Button>
        {/snippet}
      </Callout>
    {/if}

    {#if history.sessions.length === 0}
      <p class="empty-note" data-testid="recents-empty">
        No saved sessions yet. Start a prompt or comparison and it will be saved automatically in this browser.
      </p>
    {:else if history.filteredSessions.length === 0}
      <p class="empty-note" data-testid="recents-no-matches">No saved sessions match “{history.searchQuery.trim()}”.</p>
    {:else}
      <ul class="session-list" bind:this={sessionListEl} data-testid="recents-session-list">
        {#each history.filteredSessions as session, index (session.id)}
          <li
            class="session-item"
            class:active={session.id === history.activeSessionId}
            data-testid={`recent-session-${session.id}`}
          >
            <button type="button" class="session-select-btn" {disabled} onclick={() => handleResume(session.id)}>
              <span class="session-title">{session.title}</span>
              <span class="session-meta">
                <StatusBadge label={session.viewMode === 'compare' ? 'Compare' : 'Single'} />
                {#if session.pinned}
                  <StatusBadge tone="neutral" label="Pinned" />
                {/if}
                {#if session.id === history.activeSessionId}
                  <StatusBadge tone="success" label="Active" />
                {/if}
              </span>
              <span class="session-submeta">
                <span class="session-route mono">{sessionRouteSummary(session.snapshot)}</span>
                <time datetime={new Date(session.updatedAt).toISOString()}>{formatTimestamp(session.updatedAt)}</time>
              </span>
            </button>
            <div class="session-actions">
              <Button
                small
                variant="quiet"
                {disabled}
                aria-label={`${session.pinned ? 'Unpin' : 'Pin'} session ${session.title}`}
                onclick={() => history.togglePinSession(session.id)}
              >
                {session.pinned ? 'Unpin' : 'Pin'}
              </Button>
              <Button
                small
                variant="quiet"
                {disabled}
                aria-label={`Rename session ${session.title}`}
                onclick={() => startRename(session)}
              >
                Rename
              </Button>
              <Button
                small
                variant="quiet"
                {disabled}
                aria-label={`Duplicate session ${session.title}`}
                onclick={() => {
                  history.duplicateSession(session.id);
                  onClose();
                }}
              >
                Duplicate
              </Button>
              <Button
                small
                variant="quiet"
                data-delete-session
                {disabled}
                aria-label={`Delete session ${session.title}`}
                onclick={(event) => handleDelete(session.id, index, event.currentTarget)}
              >
                Delete
              </Button>
            </div>
          </li>
        {/each}
      </ul>
    {/if}
  </div>
</FormDialog>

{#if renamingSession}
  <FormDialog
    title="Rename session"
    description="Leave blank to restore the auto-generated title."
    busy={false}
    dirty={Boolean(renamingSession && renameDraft.trim() !== renamingSession.title)}
    onClose={() => {
      renamingSession = null;
      renameDraft = '';
    }}
  >
    {#snippet children(close)}
      <form class="stack" onsubmit={(event) => submitRename(event, close)}>
        <InputField
          label="Session title"
          bind:value={renameDraft}
          placeholder="Enter session title"
          autocomplete="off"
        />
        <FormActions submit="Save title" busy={false} busyLabel="Saving…">
          <Button variant="quiet" onclick={close}>Cancel</Button>
        </FormActions>
      </form>
    {/snippet}
  </FormDialog>
{/if}

{#if confirmClearOpen}
  <ConfirmDialog
    title="Clear all local sessions?"
    body="This removes all saved Playground sessions for your account in this browser. Saved parameter presets are kept."
    confirmLabel="Clear all sessions"
    danger
    onSettle={(confirmed) => {
      if (confirmed) {
        history.clearAllSessions();
      }
    }}
    onClose={() => {
      confirmClearOpen = false;
    }}
  />
{/if}

<style>
  .recents-drawer {
    display: grid;
    gap: 1rem;
  }

  .recents-toolbar {
    display: grid;
    gap: 0.75rem;
  }

  .recents-toolbar-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }

  .empty-note {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }

  .session-list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.625rem;
  }

  .session-item {
    display: grid;
    gap: 0.5rem;
    padding: 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface);
  }

  .session-item.active {
    border-color: var(--focus);
    background: var(--surface-subtle);
  }

  .session-select-btn {
    display: grid;
    gap: 0.375rem;
    width: 100%;
    padding: 0;
    border: 0;
    background: transparent;
    color: inherit;
    text-align: start;
    cursor: pointer;
    font: inherit;
  }

  .session-select-btn:focus-visible {
    outline: 2px solid var(--focus);
    outline-offset: 2px;
    border-radius: var(--radius-field);
  }

  .session-title {
    font-weight: 600;
    color: var(--foreground);
    overflow-wrap: anywhere;
  }

  .session-meta {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.375rem;
  }

  .session-submeta {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .session-route {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .session-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.25rem;
    padding-top: 0.375rem;
    border-top: 1px solid var(--border-hairline);
  }
</style>
