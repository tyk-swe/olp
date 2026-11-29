<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import SAMLIdentitiesPanel from '../saml/SAMLIdentitiesPanel.svelte';
  import { listSAMLIdentities } from '../saml/api';
  import { oidcFailureMessage } from '#lib/features/identity/login/oidcFailure.js';
  import { profileQueries } from '#lib/domain/profile/queries.js';
  import { profileKeys } from '#lib/domain/profile/profileKeys.js';
  import { userKeys } from '#lib/domain/users/userKeys.js';
  import { authLifecycle } from '#lib/session/lifecycle.js';

  import { onMount } from 'svelte';
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage, isEtagMismatch } from '#lib/management/http.js';
  import ConflictNotice from '#lib/components/ConflictNotice.svelte';
  import ReauthenticateDialog from '#lib/features/identity/profile/ReauthenticateDialog.svelte';
  import {
    acceptRemote,
    beginReload,
    conflictNotice,
    initialConcurrentEdit,
    markConflict,
    markDirty,
    markSaved,
    reconcile
  } from '#lib/editing/concurrentEdit.js';
  import { updateProfile } from '#lib/features/identity/profile/api.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { captureResult } from '#lib/editing/result.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import { useProfileIdentity } from './profileIdentity.svelte.js';
  import ActiveSessionsPanel from '#lib/features/identity/profile/ActiveSessionsPanel.svelte';
  import LocalPasswordPanel from '#lib/features/identity/profile/LocalPasswordPanel.svelte';
  import OidcIdentitiesPanel from '#lib/features/identity/profile/OidcIdentitiesPanel.svelte';
  import MFAPanel from '#lib/features/identity/mfa/MFAPanel.svelte';
  import ProfileDetailsPanel from '#lib/features/identity/profile/ProfileDetailsPanel.svelte';
  import { parseRecentAuthenticationCallback } from '#lib/features/identity/profile/recentAuthentication.js';
  import { validateDisplayName } from '#lib/features/identity/profile/validation.js';
  import { useLocalPassword } from './localPassword.svelte.js';

  const profileSave = useAction();
  let displayName = $state('');
  let displayNameError = $state('');
  let message = $state('');
  let profileEditVersion = 0;
  let profileSync = $state(initialConcurrentEdit());
  const profileConcurrentNotice = $derived(conflictNotice(profileSync));
  const queryClient = useQueryClient();

  const profile = createQuery(profileQueries.current);
  const identities = createQuery(profileQueries.oidcIdentities);
  const samlIdentities = createQuery(() => ({
    queryKey: profileKeys.saml(),
    queryFn: ({ signal }) => listSAMLIdentities(signal)
  }));
  let passwordEnrollmentNeeded = $derived(
    identities.data ? !identities.data.has_local_password : false
  );
  const password = useLocalPassword({
    profile: () => profile.data,
    snapshotEtag: () => profileSync.snapshotEtag,
    enrollmentNeeded: () => passwordEnrollmentNeeded,
    message: () => message,
    clearMessage: () => {
      message = '';
    },
    saved: async (updated) => {
      profileSync = acceptRemote(profileSync, updated.etag);
      queryClient.setQueryData(profileKeys.current(), updated);
      await refreshSecurityData();
    },
    conflicted: () => {
      profileSync = markConflict(profileSync);
    }
  });
  const identity = useProfileIdentity({
    identities: () => identities.data,
    refreshSecurityData,
    markEnrollmentVerified: password.markVerified,
    clearMessages: () => {
      password.action.reset();
      message = '';
    },
    setMessage: (value) => {
      message = value;
    }
  });

  $effect(() => {
    const value = profile.data;
    if (!value) return;
    const next = reconcile(profileSync, value.etag);
    if (next.state !== profileSync) profileSync = next.state;
    if (!next.hydrate) return;
    displayName = value.display_name;
    displayNameError = '';
  });

  onMount(() => {
    identity.identity.check(
      formProblem(
        oidcFailureMessage(
          new URLSearchParams(window.location.search).get('oidc_error')
        )
      )
    );
    const callback = parseRecentAuthenticationCallback(window.location.search);
    if (callback) {
      goto(resolve('settings/profile'), { shallow: true, replace: true });
      // Callback query parameters are only a display hint. They must never
      // directly begin a link or unlink request, because another site can
      // navigate a signed-in browser to this URL.
      identity.resumeSecurityOperation(callback.purpose, callback.resourceId);
    }
    return password.cancelExpiry;
  });

  function changeDisplayName(value: string) {
    displayName = value;
    profileEditVersion += 1;
    profileSync = markDirty(profileSync);
    const checked = captureResult(() => validateDisplayName(value));
    displayNameError = checked.ok
      ? ''
      : errorMessage(checked.error, 'Enter a valid display name.');
  }

  async function saveProfile(event: SubmitEvent) {
    event.preventDefault();
    if (!profile.data || profileSave.busy) return;
    const checked = captureResult(() => validateDisplayName(displayName));
    if (!checked.ok) {
      displayNameError = errorMessage(
        checked.error,
        'Enter a valid display name.'
      );
      return;
    }
    displayNameError = '';
    message = '';
    const snapshotEtag = profileSync.snapshotEtag;
    if (!snapshotEtag) {
      profileSave.check(formProblem('Reload your profile before saving.'));
      return;
    }
    const submittedVersion = profileEditVersion;
    await profileSave.run(
      () =>
        updateProfile(
          { ...profile.data, etag: snapshotEtag },
          { display_name: checked.value }
        ),
      async (updated) => {
        const hasInterveningEdits = profileEditVersion !== submittedVersion;
        profileSync = markSaved(updated.etag, hasInterveningEdits);
        if (!hasInterveningEdits) displayName = updated.display_name;
        queryClient.setQueryData(profileKeys.current(), updated);
        await queryClient.invalidateQueries({ queryKey: userKeys.root });
        notify(
          hasInterveningEdits
            ? 'Profile updated. You have additional unsaved changes.'
            : 'Profile updated.'
        );
        await authLifecycle.validateSession();
      },
      {
        failure: (cause) => {
          if (isEtagMismatch(cause)) {
            profileSync = markConflict(profileSync);
            return '';
          }
          return errorMessage(cause, 'The profile could not be updated.');
        }
      }
    );
  }

  async function unlinkIdentity(id: string, issuer: string) {
    if (
      !(await confirmAction({
        title: `Unlink ${issuer}?`,
        body: 'You won’t be able to sign in with this identity until you link it again.',
        confirmLabel: 'Unlink',
        danger: true
      }))
    )
      return;
    await identity.unlinkIdentity(id);
  }

  async function refetchProfile() {
    const result = await profile.refetch();
    if (result.data) profileSync = acceptRemote(profileSync, result.data.etag);
  }

  async function refreshSecurityData() {
    await Promise.all([
      refetchProfile(),
      identities.refetch(),
      queryClient.invalidateQueries({
        queryKey: profileKeys.sessionsRoot
      })
    ]);
  }

  async function reloadProfile() {
    const result = await profile.refetch();
    if (result.error) return;
    profileSync = beginReload(profileSync);
  }
</script>

<PageTitle title="Your profile" />

<PageHeader
  title="Your profile"
  description="Your name, password, linked sign-ins, and where you’re signed in."
/>
{#if identity.reauthenticationRequest}
  <ReauthenticateDialog
    title={identity.reauthenticationRequest.purpose === 'oidc_link'
      ? 'Confirm the OIDC link'
      : 'Confirm the OIDC unlink'}
    description={identity.reauthenticationRequest.purpose === 'oidc_link'
      ? 'Linking an OIDC identity changes how you sign in, so verify with your password or a usable linked identity.'
      : 'Unlinking an OIDC identity revokes every other session, so verify with your password or a usable linked identity.'}
    busy={identity.reauth.busy}
    error={identity.reauth.error}
    onOidc={identities.data?.oidc_reauthentication_available ||
    samlIdentities.data?.reauthentication_available
      ? identity.confirmWithOidc
      : undefined}
    onConfirm={identity.confirmReauthentication}
    onCancel={identity.cancelReauthentication}
  />
{/if}

{#if message}<div class="profile-message">
    <Callout tone="success">{message}</Callout>
  </div>{/if}
<ConflictNotice
  notice={profileConcurrentNotice}
  onReload={reloadProfile}
  disabled={profileSave.busy}
/>

<QueryView
  query={profile}
  loading="Loading your profile…"
  failure={errorMessage(profile.error, 'Your profile is unavailable.')}
  retryLabel="Try again"
>
  {#if profile.data}<div class="profile-grid">
      <ProfileDetailsPanel
        profile={profile.data}
        {displayName}
        {displayNameError}
        profileError={profileSave.error}
        saving={profileSave.busy}
        onDisplayName={changeDisplayName}
        onSave={saveProfile}
      />
      <SAMLIdentitiesPanel
        hasLocalPassword={identities.data?.has_local_password ?? false}
      />
      <MFAPanel
        hasLocalPassword={identities.data?.has_local_password ?? false}
        hasLinkedIdentity={(identities.data?.items.length ?? 0) > 0 ||
          Boolean(samlIdentities.data?.reauthentication_available)}
      />
      <LocalPasswordPanel
        identitiesPending={identities.isPending}
        identitiesError={identities.isError}
        enrollmentNeeded={passwordEnrollmentNeeded}
        enrollmentVerified={password.verified}
        bind:currentPassword={password.fields.currentPassword}
        bind:newPassword={password.fields.newPassword}
        bind:confirmPassword={password.fields.confirmPassword}
        passwordError={password.action.error}
        saving={password.action.busy}
        onRetryIdentities={() => identities.refetch()}
        onVerifyEnrollment={password.verify}
        onSave={password.save}
      />
      <OidcIdentitiesPanel
        identities={identities.data}
        pending={identities.isPending}
        failed={identities.isError}
        pendingAction={identity.pendingIdentityAction}
        busy={identity.identity.key}
        error={identity.identity.error}
        onRetry={() => identities.refetch()}
        onCompletePending={identity.completePendingIdentityAction}
        onLink={identity.linkIdentity}
        onUnlink={unlinkIdentity}
      />
    </div>
    <ActiveSessionsPanel />{/if}
</QueryView>

<style>
  .profile-message {
    margin-top: 1.5rem;
  }

  .profile-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    align-items: start;
    gap: var(--space);
    margin-top: 1.5rem;
  }

  .profile-grid > :global(.card) {
    margin-top: 0;
  }

  @media (max-width: 64rem) {
    .profile-grid {
      grid-template-columns: 1fr;
    }
  }
</style>
