<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Button from '#lib/components/Button.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { confirmAction } from '#lib/components/confirm.js';
  import { useMutationIntents } from '#lib/editing/mutationIntent.svelte.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import InvitationForm from './InvitationForm.svelte';
  import {
    invitationServerFields,
    validateInvitation,
    type InvitationDraft,
    type InvitationField
  } from './invitationValidation';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { invitationKeys } from '#lib/features/identity/invitations/api.js';

  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import {
    createInvitation,
    listInvitationPage,
    revokeInvitation,
    type Invitation,
    type InvitationSecret
  } from '#lib/features/identity/invitations/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import { emptyCursorHistory } from '#lib/listing/pagination.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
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
  const invitationsEmpty = $derived(!invitations.data?.items.length && pagination.history.length === 0);

  async function invite(draft: InvitationDraft) {
    if (!canManage || !capabilities.localLoginEnabled) return false;
    const checked = validateInvitation(draft);
    if (!write.check(checked)) return false;
    const created = await write.run(
      () =>
        intents.submit('create', checked.value, (submission, requestId) =>
          createInvitation(submission.email, submission.role, submission.expiresInHours, requestId)
        ),
      (result) => {
        invitationSecret = result;
        notify('Invitation created.');
      },
      { key: 'invite', serverFields: invitationServerFields }
    );
    if (created)
      await write.run(() => invitations.refetch({ throwOnError: true }), undefined, {
        key: 'invite',
        failure: (cause) => `Invitation created, but refreshing failed. ${errorMessage(cause)}`
      });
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
      () => intents.submit(`invitation-${id}`, id, (input, requestId) => revokeInvitation(input, requestId)),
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
        <Button variant="primary" data-autofocus onclick={close}>I have shared it</Button>
      </div>
    {/snippet}
  </SecretDialog>
{/if}

<FormErrorSummary message={write.error} />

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

<QueryTable
  query={invitations}
  rows={invitations.data?.items}
  key={(invitation) => invitation.id}
  label="Invitations"
  loading="Loading invitation history…"
  busy={invitations.isPlaceholderData}
  emptyWhen={invitationsEmpty}
  emptyTitle="No invitations yet"
  emptyText="Send an invitation above to add a teammate to the console."
  columns={['Email / invited by', 'Role', 'Status', 'Expires / created', { label: 'Actions', hidden: true }]}
  pages={invitationsEmpty
    ? undefined
    : { state: pagination, next: invitations.data?.nextCursor, label: 'Invitation pages' }}
>
  {#snippet row(invitation)}
    <td>
      <strong>{invitation.email}</strong><br /><small>Invited by {invitedBy(invitation)}</small>
    </td>
    <td><StatusBadge label={stateTitle(invitation.role)} /></td>
    <td>
      <StatusBadge
        label={stateTitle(invitation.status)}
        tone={invitation.status === 'accepted'
          ? 'success'
          : invitation.status === 'pending'
            ? 'warning'
            : invitation.status === 'revoked'
              ? 'danger'
              : 'neutral'}
      />{#if invitation.accepted_at}<br /><small>
          Accepted {formatDate(invitation.accepted_at)}{#if invitation.accepted_by_email}
            by {invitation.accepted_by_email}{/if}
        </small>{/if}{#if invitation.revoked_at}<br /><small>
          Revoked {formatDate(invitation.revoked_at)}{#if invitation.revoked_by_email}
            by {invitation.revoked_by_email}{/if}
        </small>{/if}
    </td>
    <td>
      {formatDate(invitation.expires_at)}<br /><small>Created {formatDate(invitation.created_at)}</small>
    </td>
    <td>
      {#if canManage && invitation.status === 'pending'}<Button
          variant="danger"
          small
          busy={write.key === `invitation-${invitation.id}`}
          srContext={`invitation for ${invitation.email}`}
          onclick={() => removeInvitation(invitation.id, invitation.email)}
          disabled={write.busy || invitations.isPlaceholderData}
        >
          Revoke
        </Button>{/if}
    </td>
  {/snippet}
</QueryTable>

<style>
  .form-actions {
    justify-content: flex-end;
    margin-top: var(--space);
  }
</style>
