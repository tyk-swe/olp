<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import Callout from '#lib/components/Callout.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import ManagementTokenForm from './ManagementTokenForm.svelte';
  import { tokenServerFields, validateToken, type TokenDraft, type TokenField } from './tokenDraft';
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import { managementTokenKeys } from '#lib/features/identity/tokens/api.js';
  import {
    createManagementToken,
    listManagementTokenPage,
    revokeManagementToken,
    type ManagementToken,
    type ManagementTokenSecret
  } from '#lib/features/identity/tokens/api.js';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { emptyCursorHistory } from '#lib/listing/pagination.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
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
  let creatingDirty = $state(false);
  let tokenSecret = $state<ManagementTokenSecret | null>(null);

  const tokens = createQuery(() => ({
    queryKey: managementTokenKeys.page(pagination.cursor),
    queryFn: ({ signal }) => listManagementTokenPage(pagination.cursor, signal),
    enabled: isOwner,
    placeholderData: keepPreviousData
  }));
  const tokensEmpty = $derived(!tokens.data?.items.length && pagination.history.length === 0);
  const projects = createQuery(() => ({ ...projectQueries.all(), enabled: isOwner }));
  const projectNames = $derived(new Map((projects.data ?? []).map((item) => [item.id, item.name])));

  function projectScopeLabel(token: ManagementToken): string {
    if (token.all_projects) return 'All projects';
    const names = (token.project_ids ?? []).map((id) => projectNames.get(id) ?? id).join(', ');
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
        expiresAt: new Date(Date.now() + checked.value.expiresInDays * 24 * 60 * 60 * 1000).toISOString()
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
        acceptPrefix: 'Management token created, but refreshing failed.'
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
        <Button variant="primary" data-autofocus onclick={close}>I have saved it</Button>
      </div>
    {/snippet}
  </SecretDialog>
{/if}

{#if pageError && !creating}<Callout tone="danger">
    {pageError}
  </Callout>{/if}

{#if isOwner}
  <div class="toolbar">
    <div class="page-actions">
      <Button
        variant="primary"
        onclick={() => {
          createMutation.reset();
          creating = true;
        }}
      >
        New token
      </Button>
    </div>
  </div>
{/if}
{#if isOwner && creating}
  <FormDialog
    title="New management token"
    placement="side"
    dirty={creatingDirty}
    busy={createMutation.busy}
    onClose={() => {
      creating = false;
      creatingDirty = false;
    }}
  >
    <ManagementTokenForm
      submitting={createMutation.busy}
      error={createMutation.error}
      errors={createMutation.fieldErrors}
      {projects}
      onSubmit={create}
      onDirtyChange={(dirty) => (creatingDirty = dirty)}
    />
  </FormDialog>
{/if}

{#if isOwner}
  <QueryTable
    query={tokens}
    rows={tokens.data?.items}
    key={(token) => token.id}
    label="Management tokens"
    loading="Loading management tokens…"
    errorTitle="Tokens could not be loaded"
    busy={tokens.isPlaceholderData}
    emptyWhen={tokensEmpty}
    emptyTitle="No management tokens yet"
    emptyText="Create a management token for CI pipelines, Terraform, or automated administration."
    columns={[
      'Name / created by',
      'Scopes',
      'Projects',
      'Status',
      'Expires / created',
      { label: 'Actions', hidden: true }
    ]}
    pages={tokensEmpty
      ? undefined
      : { state: pagination, next: tokens.data?.nextCursor, label: 'Management token pages' }}
  >
    {#snippet emptyAction()}
      <Button
        variant="primary"
        onclick={() => {
          createMutation.reset();
          creating = true;
        }}
      >
        New token
      </Button>
    {/snippet}
    {#snippet row(token)}
      <td>
        <strong>{token.name}</strong><br /><small>Created by {token.created_by_email}</small>
      </td>
      <td><code>{token.scopes.join(', ')}</code></td>
      <td>{projectScopeLabel(token)}</td>
      <td>
        <StatusBadge
          label={stateTitle(status(token))}
          tone={status(token) === 'active'
            ? 'success'
            : status(token) === 'expired'
              ? 'warning'
              : status(token) === 'revoked'
                ? 'danger'
                : 'neutral'}
        />{#if token.revoked_at}<br /><small>Revoked {formatDate(token.revoked_at)}</small>{/if}
      </td>
      <td>
        {formatDate(token.expires_at)}<br /><small>Created {formatDate(token.created_at)}</small>
      </td>
      <td>
        {#if status(token) === 'active'}<Button
            variant="danger"
            small
            busy={revokeMutation.key === `revoke-${token.id}`}
            srContext={token.name}
            onclick={() => revoke(token)}
            disabled={busy || tokens.isPlaceholderData}
          >
            Revoke
          </Button>{/if}
      </td>
    {/snippet}
  </QueryTable>
{/if}

<style>
  .form-actions {
    justify-content: flex-end;
    margin-top: var(--space);
  }
</style>
