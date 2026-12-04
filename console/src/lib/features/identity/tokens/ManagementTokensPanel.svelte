<script lang="ts">
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import Callout from '#lib/components/Callout.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import QueryView from '#lib/components/QueryView.svelte';
  import ManagementTokenForm from './ManagementTokenForm.svelte';
  import {
    tokenServerFields,
    validateToken,
    type TokenDraft,
    type TokenField
  } from './tokenDraft';
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import { managementTokenKeys } from '#lib/features/identity/tokens/tokenKeys.js';
  import {
    createManagementToken,
    listManagementTokenPage,
    revokeManagementToken,
    type ManagementToken,
    type ManagementTokenSecret
  } from '#lib/features/identity/tokens/api.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { errorMessage } from '#lib/management/http.js';
  import {
    cursorPaginationProps,
    emptyCursorHistory
  } from '#lib/listing/pagination.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import SecretDialog from '#lib/components/SecretDialog.svelte';
  import { formatDate, stateTitle } from '#lib/format.js';

  const createMutation = useMutation<TokenField>();
  const revokeMutation = useMutation();
  const busy = $derived(createMutation.busy || revokeMutation.busy);
  const pageError = $derived(createMutation.error || revokeMutation.error);

  function status(token: ManagementToken): string {
    if (token.revoked_at) return 'revoked';
    if (new Date(token.expires_at).getTime() <= Date.now()) return 'expired';
    return 'active';
  }

  const access = useRole();
  const isOwner = $derived(access.allows('POST /api/v1/management-tokens'));
  const pagination = $state(emptyCursorHistory());
  let creating = $state(false);
  let tokenSecret = $state<ManagementTokenSecret | null>(null);

  const tokens = createQuery(() => ({
    queryKey: managementTokenKeys.page(pagination.cursor),
    queryFn: ({ signal }) => listManagementTokenPage(pagination.cursor, signal),
    enabled: isOwner,
    placeholderData: keepPreviousData
  }));
  const nextCursor = $derived(
    tokens.isPlaceholderData ? undefined : tokens.data?.nextCursor
  );
  const projects = createQuery(() => ({
    ...projectQueries.all(),
    enabled: isOwner
  }));
  const projectNames = $derived(
    new Map((projects.data ?? []).map((item) => [item.id, item.name]))
  );

  usePrincipalLifetime(() => {
    tokenSecret = null;
    creating = false;
  });

  function projectScopeLabel(token: ManagementToken): string {
    if (token.all_projects) return 'All projects';
    const names = (token.project_ids ?? [])
      .map((id) => projectNames.get(id) ?? id)
      .join(', ');
    return names || 'No projects';
  }

  async function create(draft: TokenDraft) {
    if (!isOwner || busy) return false;
    const checked = validateToken(draft);
    if (!createMutation.check(checked)) return false;
    revokeMutation.dismiss();
    return createMutation.submitBuilt(
      checked.value,
      () => ({
        ...checked.value,
        expiresAt: new Date(
          Date.now() + checked.value.expiresInDays * 24 * 60 * 60 * 1000
        ).toISOString()
      }),
      (submission, requestId) =>
        createManagementToken(
          submission.name,
          submission.scopes,
          submission.expiresAt,
          submission.projectIds,
          requestId
        ),
      async (result) => {
        tokenSecret = result;
        creating = false;
        await tokens.refetch({ throwOnError: true });
      },
      {
        key: 'create',
        serverFields: tokenServerFields,
        failure: (cause, stage) =>
          stage === 'accept'
            ? `Management token created, but refreshing failed. ${errorMessage(cause)}`
            : errorMessage(cause)
      }
    );
  }

  async function revoke(token: ManagementToken) {
    if (busy) return;
    if (
      !(await confirmAction({
        title: `Revoke ${token.name}?`,
        body: 'Automation using this token loses access right away. You can’t undo this.',
        confirmLabel: 'Revoke token',
        danger: true
      }))
    )
      return;
    createMutation.dismiss();
    await revokeMutation.submit(
      [token.id, token.etag] as const,
      (input, requestId) => revokeManagementToken(...input, requestId),
      async (_value, current) => {
        await tokens.refetch();
        if (current()) notify('Token revoked');
      },
      { key: `revoke-${token.id}` }
    );
  }
</script>

{#if tokenSecret}
  {@const created = tokenSecret}
  <SecretDialog
    title="Copy the token secret now."
    description={`The secret is displayed once and expires at ${formatDate(created.expires_at)}. Store it somewhere safe; it cannot be recovered.`}
    onClose={() => (tokenSecret = null)}
  >
    {#snippet children(close)}
      <code class="code-block">{created.secret}</code>
      <div class="form-actions">
        <CopyButton
          value={created.secret}
          label="Copy token"
          copiedLabel="Token copied"
          class="button button-secondary"
        />
        <button
          class="button button-primary"
          type="button"
          data-autofocus
          onclick={close}
        >
          I have saved it
        </button>
      </div>
    {/snippet}
  </SecretDialog>
{/if}

{#if pageError && !creating}<Callout tone="danger">
    {pageError}
  </Callout>{/if}

{#if !isOwner}
  <ReadOnlyNote>Only owners can manage management tokens.</ReadOnlyNote>
{:else}
  <div class="toolbar">
    <p class="lede">
      Tokens let scripts and CI call the management API with only the
      permissions you pick. Each secret is shown once.
    </p>
    <div class="page-actions">
      <button
        class="button button-primary"
        type="button"
        onclick={() => {
          createMutation.reset();
          creating = true;
        }}
      >
        New token
      </button>
    </div>
  </div>
{/if}
{#if isOwner && creating}
  <Dialog
    title="New management token"
    placement="side"
    onClose={() => (creating = false)}
  >
    <ManagementTokenForm
      submitting={createMutation.busy}
      error={createMutation.error}
      errors={createMutation.fieldErrors}
      {projects}
      onSubmit={create}
    />
  </Dialog>
{/if}

{#if isOwner}
  <QueryView
    query={tokens}
    loading="Loading management tokens…"
    errorTitle="Tokens could not be loaded"
    failure={errorMessage(tokens.error)}
    emptyWhen={!tokens.data?.items.length && pagination.history.length === 0}
    updating={tokens.isPlaceholderData}
  >
    {#snippet empty()}
      <EmptyState title="No management tokens yet">
        Create one when a script or pipeline needs to manage this installation.
      </EmptyState>
    {/snippet}
    <ScrollTable label="Management tokens" busy={tokens.isPlaceholderData}>
      <table class="data-table">
        <thead>
          <tr>
            <th>Name / created by</th><th>Scopes</th><th>Projects</th><th>
              Status
            </th><th>Expires / created</th><th>
              <span class="sr-only">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {#each tokens.data?.items ?? [] as token (token.id)}
            <tr>
              <td>
                <strong>{token.name}</strong><br /><small>
                  Created by {token.created_by_email}
                </small>
              </td><td><code>{token.scopes.join(', ')}</code></td>
              <td>{projectScopeLabel(token)}</td>
              <td>
                <span
                  class:success={status(token) === 'active'}
                  class:warning={status(token) === 'expired'}
                  class:danger={status(token) === 'revoked'}
                  class="badge"
                >
                  {stateTitle(status(token))}
                </span>{#if token.revoked_at}<br /><small>
                    Revoked {formatDate(token.revoked_at)}
                  </small>{/if}
              </td>
              <td>
                {formatDate(token.expires_at)}<br /><small>
                  Created {formatDate(token.created_at)}
                </small>
              </td>
              <td>
                {#if status(token) === 'active'}<button
                    class="button button-danger button-sm"
                    type="button"
                    onclick={() => revoke(token)}
                    disabled={busy || tokens.isPlaceholderData}
                  >
                    Revoke
                  </button>{/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </ScrollTable>
    <CursorPagination
      {...cursorPaginationProps(pagination, nextCursor)}
      label="Management token pages"
    />
  </QueryView>
{/if}

<style>
  .form-actions {
    justify-content: flex-end;
    margin-top: var(--space);
  }

  td small {
    color: var(--foreground-muted);
  }
</style>
