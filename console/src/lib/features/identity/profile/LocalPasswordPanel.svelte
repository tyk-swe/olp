<script lang="ts">
  import InputField from '#lib/components/InputField.svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { PASSWORD_TOO_SHORT } from '#lib/passwordPolicy.js';

  type Props = {
    identitiesPending: boolean;
    identitiesError: boolean;
    enrollmentNeeded: boolean;
    enrollmentVerified: boolean;
    currentPassword: string;
    newPassword: string;
    confirmPassword: string;
    passwordError: string;
    saving: boolean;
    onRetryIdentities: () => void;
    onVerifyEnrollment: () => void | Promise<void>;
    onSave: (event: SubmitEvent) => void | Promise<void>;
  };

  let {
    identitiesPending,
    identitiesError,
    enrollmentNeeded,
    enrollmentVerified,
    currentPassword = $bindable(),
    newPassword = $bindable(),
    confirmPassword = $bindable(),
    passwordError,
    saving,
    onRetryIdentities,
    onVerifyEnrollment,
    onSave
  }: Props = $props();
</script>

<form class="card stack-card" aria-busy={identitiesPending} onsubmit={onSave}>
  <h2>
    {identitiesPending || identitiesError
      ? 'Local password'
      : enrollmentNeeded
        ? 'Add a local password'
        : 'Change password'}
  </h2>
  {#if identitiesPending}
    <Skeleton label="Checking your sign-in methods…" rows={3} />
  {:else if identitiesError}
    <Callout tone="danger">
      Your sign-in methods are unavailable.
      {#snippet actions()}<Button small onclick={onRetryIdentities}>Try again</Button>{/snippet}
    </Callout>
  {:else if enrollmentNeeded && !enrollmentVerified}
    <p class="section-help">Requires a fresh IdP sign-in.</p>
    <FieldError id="password-error" message={passwordError} />
    <Button variant="primary" busy={saving} onclick={onVerifyEnrollment}>
      {saving ? 'Redirecting…' : 'Verify identity with OIDC'}
    </Button>
  {:else}
    {#if !enrollmentNeeded}
      <InputField
        label="Current password"
        bind:value={currentPassword}
        type="password"
        autocomplete="current-password"
        externalErrorId={passwordError ? 'password-error' : undefined}
      />
    {/if}
    <InputField
      label="New password"
      bind:value={newPassword}
      type="password"
      autocomplete="new-password"
      hint={PASSWORD_TOO_SHORT}
      externalErrorId={passwordError ? 'password-error' : undefined}
    />
    <InputField
      label="Confirm new password"
      bind:value={confirmPassword}
      type="password"
      autocomplete="new-password"
      externalErrorId={passwordError ? 'password-error' : undefined}
    />
    <FieldError id="password-error" message={passwordError} />
    <Button variant="primary" busy={saving} type="submit">
      {saving ? 'Saving…' : enrollmentNeeded ? 'Add local password' : 'Change password'}
    </Button>
    <p class="section-help">Revokes all other sessions.</p>
  {/if}
</form>
