<script lang="ts">
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import {
    useMutationIntents,
    usePrincipalLifetime
  } from '#lib/editing/mutationIntent.svelte.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import QueryView from '#lib/components/QueryView.svelte';
  import InvitationForm from './InvitationForm.svelte';
  import {
    invitationServerFields,
    validateInvitation,
    type InvitationDraft,
    type InvitationField
  } from './invitationValidation';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { invitationKeys } from '#lib/features/identity/invitations/invitationKeys.js';

  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import {
    createInvitation,
    listInvitationPage,
    revokeInvitation,
    type Invitation,
    type InvitationSecret
  } from '#lib/features/identity/invitations/api.js';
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

  const write = useAction<InvitationField>();
  const intents = useMutationIntents();

  /** The id is the fallback for an operator whose account no longer exists. */
  function invitedBy(invitation: Invitation): string {
    return invitation.invited_by_email ?? invitation.invited_by;
  }

  const capabilities = useServiceCapabilities();
  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/invitations'));
  const pagination = $state(emptyCursorHistory());
  let invitationSecret = $state<InvitationSecret | null>(null);

  const invitations = createQuery(() => ({
    queryKey: invitationKeys.page(pagination.cursor),
    queryFn: ({ signal }) => listInvitationPage(pagination.cursor, signal),
    placeholderData: keepPreviousData
  }));
  const nextCursor = $derived(
    invitations.isPlaceholderData ? undefined : invitations.data?.nextCursor
  );

  usePrincipalLifetime(() => {
    invitationSecret = null;
  });

  async function invite(draft: InvitationDraft) {
    if (!canManage || !capabilities.localLoginEnabled) return false;
    const checked = validateInvitation(draft);
    if (!write.check(checked)) return false;
    const created = await write.run(
      () =>
        intents.submit('create', checked.value, (submission, requestId) =>
          createInvitation(
            submission.email,
            submission.role,
            submission.expiresInHours,
            requestId
          )
        ),
      (result) => {
        invitationSecret = result;
        notify('Invitation created.');
      },
      { key: 'invite', serverFields: invitationServerFields }
    );
    if (created)
      await write.run(
        () => invitations.refetch({ throwOnError: true }),
        undefined,
        {
          key: 'invite',
          failure: (cause) =>
            `Invitation created, but refreshing failed. ${errorMessage(cause)}`
        }
      );
    return created;
  }

  async function removeInvitation(id: string, invitationEmail: string) {
    if (
      !(await confirmAction({
        title: `Revoke the invitation for ${invitationEmail}?`,
        body: 'The link in their email stops working.',
        confirmLabel: 'Revoke invitation',
        danger: true
      }))
    )
      return;
    await write.run(
      () =>
        intents.submit(`invitation-${id}`, id, (input, requestId) =>
          revokeInvitation(input, requestId)
        ),
      async () => {
        await invitations.refetch();
        notify('Invitation revoked.');
      },
      { key: `invitation-${id}` }
    );
  }

  function invitationLink() {
    if (!invitationSecret) return '';
    // Keep the one-time token in the URL fragment so it is never sent in an
    // HTTP request, Referer header, or static-console access log.
    return `${window.location.origin}/invitations/accept#token=${encodeURIComponent(invitationSecret.token)}`;
  }
</script>

{#if invitationSecret}
  <SecretDialog
    title="Copy the invitation link now."
    description={`The token is displayed once and expires at ${formatDate(invitationSecret.invitation.expires_at)}.`}
    onClose={() => (invitationSecret = null)}
  >
    {#snippet children(close)}
      <code class="code-block">{invitationLink()}</code>
      <div class="form-actions">
        <CopyButton
          value={invitationLink()}
          label="Copy invitation link"
          copiedLabel="Link copied"
          class="button button-secondary"
        />
        <button
          class="button button-primary"
          type="button"
          data-autofocus
          onclick={close}
        >
          I have shared it
        </button>
      </div>
    {/snippet}
  </SecretDialog>
{/if}

{#if write.error}<div class="inline-problem" role="alert">
    {write.error}
  </div>{/if}

{#if !canManage}
  <ReadOnlyNote>
    Your role can view invitations but not create or revoke them.
  </ReadOnlyNote>
{/if}
<InvitationForm
  {canManage}
  pending={capabilities.pending}
  failed={Boolean(capabilities.error)}
  loginEnabled={capabilities.localLoginEnabled}
  onRetry={() => capabilities.retry()}
  creating={write.key === 'invite'}
  errors={write.fieldErrors}
  onSubmit={invite}
/>

<QueryView
  query={invitations}
  loading="Loading invitation history…"
  failure={errorMessage(invitations.error)}
  emptyWhen={!invitations.data?.items.length && pagination.history.length === 0}
  updating={invitations.isPlaceholderData}
>
  {#snippet empty()}
    <EmptyState title="No invitations yet">
      Invite someone by email and choose their role.
    </EmptyState>
  {/snippet}
  <ScrollTable label="Invitations" busy={invitations.isPlaceholderData}>
    <table class="data-table">
      <thead>
        <tr>
          <th>Email / invited by</th><th>Role</th><th>Status</th><th>
            Expires / created
          </th><th><span class="sr-only">Actions</span></th>
        </tr>
      </thead>
      <tbody>
        {#each invitations.data?.items ?? [] as invitation (invitation.id)}
          <tr>
            <td>
              <strong>{invitation.email}</strong><br /><small>
                Invited by {invitedBy(invitation)}
              </small>
            </td><td>
              <span class="badge">{stateTitle(invitation.role)}</span>
            </td>
            <td>
              <span
                class:success={invitation.status === 'accepted'}
                class:warning={invitation.status === 'pending'}
                class:danger={invitation.status === 'revoked'}
                class="badge"
              >
                {stateTitle(invitation.status)}
              </span>{#if invitation.accepted_at}<br /><small>
                  Accepted {formatDate(
                    invitation.accepted_at
                  )}{#if invitation.accepted_by_email}
                    by {invitation.accepted_by_email}{/if}
                </small>{/if}{#if invitation.revoked_at}<br /><small>
                  Revoked {formatDate(
                    invitation.revoked_at
                  )}{#if invitation.revoked_by_email}
                    by {invitation.revoked_by_email}{/if}
                </small>{/if}
            </td>
            <td>
              {formatDate(invitation.expires_at)}<br /><small>
                Created {formatDate(invitation.created_at)}
              </small>
            </td>
            <td>
              {#if canManage && invitation.status === 'pending'}<button
                  class="button button-danger button-sm"
                  type="button"
                  onclick={() =>
                    removeInvitation(invitation.id, invitation.email)}
                  disabled={write.busy || invitations.isPlaceholderData}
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
    label="Invitation pages"
  />
</QueryView>

<style>
  td small {
    color: var(--foreground-muted);
  }

  .form-actions {
    justify-content: flex-end;
    margin-top: var(--space);
  }
</style>
