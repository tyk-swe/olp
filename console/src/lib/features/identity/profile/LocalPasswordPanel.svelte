<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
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
      {#snippet actions()}<button
          class="button button-secondary button-sm"
          type="button"
          onclick={onRetryIdentities}
        >
          Try again
        </button>{/snippet}
    </Callout>
  {:else if enrollmentNeeded && !enrollmentVerified}
    <p class="section-help">
      A fresh identity-provider sign-in is required before adding a durable
      local credential.
    </p>
    {#if passwordError}<p id="password-error" class="field-error" role="alert">
        {passwordError}
      </p>{/if}
    <button
      class="button button-primary"
      type="button"
      onclick={onVerifyEnrollment}
      disabled={saving}
      aria-busy={saving}
    >
      {saving ? 'Redirecting…' : 'Verify identity with OIDC'}
    </button>
  {:else}
    {#if !enrollmentNeeded}<div class="form-field">
        <label for="current-password">Current password</label>
        <input
          id="current-password"
          bind:value={currentPassword}
          type="password"
          autocomplete="current-password"
          aria-invalid={Boolean(passwordError)}
          aria-describedby={passwordError ? 'password-error' : undefined}
        />
      </div>{/if}
    <div class="form-field">
      <label for="new-password">New password</label>
      <input
        id="new-password"
        bind:value={newPassword}
        type="password"
        autocomplete="new-password"
        aria-invalid={Boolean(passwordError)}
        aria-describedby={passwordError
          ? 'new-password-help password-error'
          : 'new-password-help'}
      />
      <small id="new-password-help">{PASSWORD_TOO_SHORT}</small>
    </div>
    <div class="form-field">
      <label for="confirm-password">Confirm new password</label>
      <input
        id="confirm-password"
        bind:value={confirmPassword}
        type="password"
        autocomplete="new-password"
        aria-invalid={Boolean(passwordError)}
        aria-describedby={passwordError ? 'password-error' : undefined}
      />
    </div>
    {#if passwordError}<p id="password-error" class="field-error" role="alert">
        {passwordError}
      </p>{/if}
    <button
      class="button button-primary"
      type="submit"
      disabled={saving}
      aria-busy={saving}
    >
      {saving
        ? 'Saving…'
        : enrollmentNeeded
          ? 'Add local password'
          : 'Change password'}
    </button>
    <p class="section-help">
      This change revokes every previous session and rotates this browser to a
      new session.
    </p>
  {/if}
</form>
