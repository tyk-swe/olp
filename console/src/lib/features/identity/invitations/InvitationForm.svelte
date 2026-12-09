<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { stateTitle } from '#lib/format.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import { FIXED_ROLES } from '#lib/management/enums.js';
  import type { InvitationDraft, InvitationField } from './invitationValidation';

  let {
    canManage,
    pending,
    failed,
    loginEnabled,
    onRetry,
    creating,
    errors,
    onSubmit
  }: {
    canManage: boolean;
    pending: boolean;
    failed: boolean;
    loginEnabled: boolean;
    onRetry: () => void;
    creating: boolean;
    errors: FieldErrors<InvitationField>;
    onSubmit: (draft: InvitationDraft) => Promise<boolean>;
  } = $props();

  // The API defaults to seven days and rejects anything over thirty.
  const DEFAULT_EXPIRY_HOURS = 7 * 24;
  const expiryChoices = [
    { value: 24, label: '24 hours' },
    { value: 3 * 24, label: '3 days' },
    { value: DEFAULT_EXPIRY_HOURS, label: '7 days' },
    { value: 14 * 24, label: '14 days' },
    { value: 30 * 24, label: '30 days' }
  ];

  function newDraft(): InvitationDraft {
    return { email: '', role: 'developer', expiresInHours: DEFAULT_EXPIRY_HOURS };
  }

  const draft = $state(newDraft());

  async function invite(event: SubmitEvent) {
    event.preventDefault();
    const form = event.currentTarget as HTMLFormElement;
    if (await onSubmit(draft)) draft.email = '';
    else await focusFormError(form);
  }
</script>

<section class="card stack-card" aria-labelledby="invite-heading">
  <h2 id="invite-heading">Invite by email</h2>
  <p class="section-help">The invitation link is shown once. No email service is required.</p>
  {#if pending}
    <Skeleton label="Checking invitation availability…" rows={1} />
  {:else if failed}
    <Callout tone="danger">
      Invitation availability could not be checked.
      {#snippet actions()}<Button small onclick={onRetry}>Retry</Button>{/snippet}
    </Callout>
  {:else if !loginEnabled}
    <Callout>
      Password invitations require local sign-in. Configure an OIDC role mapping and ask the member to sign in with
      single sign-on.
    </Callout>
  {/if}
  <form class="invite-form" onsubmit={invite} novalidate>
    <InputField
      label="Email address"
      error={errors.email}
      type="email"
      autocomplete="email"
      bind:value={draft.email}
      placeholder="person@example.com"
      disabled={!canManage || !loginEnabled}
    />
    <SelectField
      label="Role"
      error={errors.role}
      bind:value={draft.role}
      disabled={!canManage || !loginEnabled}
      options={FIXED_ROLES.map((value) => ({ value, label: stateTitle(value) }))}
    />
    <SelectField
      label="Expires in"
      error={errors.expiresInHours}
      bind:value={draft.expiresInHours}
      disabled={!canManage || !loginEnabled}
      options={expiryChoices}
    />
    <Button variant="primary" type="submit" disabled={!canManage || !loginEnabled || creating} aria-busy={creating}>
      {creating ? 'Creating…' : 'Create invitation'}
    </Button>
  </form>
</section>

<style>
  .invite-form {
    display: grid;
    grid-template-columns: minmax(0, 2fr) minmax(0, 1fr) minmax(0, 1fr);
    align-items: start;
    gap: var(--space);
  }

  .invite-form > :global(.button) {
    grid-column: 1 / -1;
  }

  @media (max-width: 40rem) {
    .invite-form {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
