<script lang="ts">
  import FormField from '#lib/components/FormField.svelte';
  import Button from '#lib/components/Button.svelte';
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
      {#snippet actions()}<Button small onclick={onRetryIdentities}>Try again</Button>{/snippet}
    </Callout>
  {:else if enrollmentNeeded && !enrollmentVerified}
    <p class="section-help">A fresh identity-provider sign-in is required before adding a durable local credential.</p>
    {#if passwordError}<p id="password-error" class="field-error" role="alert">
        {passwordError}
      </p>{/if}
    <Button variant="primary" busy={saving} onclick={onVerifyEnrollment}>
      {saving ? 'Redirecting…' : 'Verify identity with OIDC'}
    </Button>
  {:else}
    {#if !enrollmentNeeded}<FormField label="Current password">
        {#snippet control(attributes)}
          <input
            {...attributes}
            bind:value={currentPassword}
            type="password"
            autocomplete="current-password"
            aria-invalid={Boolean(passwordError)}
            aria-describedby={passwordError ? 'password-error' : undefined}
          />
        {/snippet}
      </FormField>{/if}
    <FormField label="New password">
      {#snippet control(attributes)}
        <input
          {...attributes}
          bind:value={newPassword}
          type="password"
          autocomplete="new-password"
          aria-invalid={Boolean(passwordError)}
          aria-describedby={passwordError ? 'new-password-help password-error' : 'new-password-help'}
        />
        <small id="new-password-help">{PASSWORD_TOO_SHORT}</small>
      {/snippet}
    </FormField>
    <FormField label="Confirm new password">
      {#snippet control(attributes)}
        <input
          {...attributes}
          bind:value={confirmPassword}
          type="password"
          autocomplete="new-password"
          aria-invalid={Boolean(passwordError)}
          aria-describedby={passwordError ? 'password-error' : undefined}
        />
      {/snippet}
    </FormField>
    {#if passwordError}<p id="password-error" class="field-error" role="alert">
        {passwordError}
      </p>{/if}
    <Button variant="primary" busy={saving} type="submit">
      {saving ? 'Saving…' : enrollmentNeeded ? 'Add local password' : 'Change password'}
    </Button>
    <p class="section-help">This change revokes every previous session and rotates this browser to a new session.</p>
  {/if}
</form>
