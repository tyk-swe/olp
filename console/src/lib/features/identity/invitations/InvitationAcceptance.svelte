<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { onDestroy, onMount } from 'svelte';
  import { authenticationCapabilities } from '#lib/session/api.js';
  import { acceptInvitation } from '#lib/session/authentication.js';
  import {
    ApiProblem,
    applyServerFieldErrors,
    errorMessage
  } from '#lib/management/http.js';
  import { authLifecycle } from '#lib/session/lifecycle.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { readResult } from '#lib/editing/result.js';
  import SetupFrame from '#lib/shell/SetupFrame.svelte';
  import {
    PASSWORD_MAX_LENGTH,
    PASSWORD_MIN_LENGTH,
    PASSWORD_TOO_SHORT
  } from '#lib/passwordPolicy.js';

  import {
    type InvitationAcceptanceErrors,
    type InvitationAcceptanceValues,
    validateInvitationAcceptance
  } from '#lib/features/identity/invitations/invitationValidation.js';

  let token = $state('');
  let view = $state<
    'checking' | 'ready' | 'invalid' | 'expired' | 'blocked' | 'unavailable'
  >('checking');
  const values = $state<InvitationAcceptanceValues>({
    displayName: '',
    password: '',
    confirmPassword: ''
  });
  let errors = $state<InvitationAcceptanceErrors>({});
  let message = $state('');
  const accept = useAction(undefined, 'authentication');
  const controller = new AbortController();

  async function checkPolicy() {
    view = 'checking';
    message = '';
    const result = await readResult(() =>
      authenticationCapabilities(controller.signal)
    );
    if (result.ok) {
      view = result.value.local_login_enabled ? 'ready' : 'blocked';
      return;
    }
    if (controller.signal.aborted) return;
    message = errorMessage(
      result.error,
      'Invitation availability could not be checked.'
    );
    view = 'unavailable';
  }

  const serverFields: Record<string, keyof InvitationAcceptanceValues> = {
    display_name: 'displayName',
    password: 'password'
  };

  onMount(() => {
    const fragment = new URLSearchParams(
      window.location.hash.replace(/^#/, '')
    );
    token = fragment.get('token') ?? '';

    if (token) void checkPolicy();
    else view = 'invalid';

    const scrub = window.setTimeout(
      () =>
        goto(resolve('invitations/accept'), { shallow: true, replace: true }),
      0
    );

    return () => {
      controller.abort();
      window.clearTimeout(scrub);
      token = '';
      values.password = '';
      values.confirmPassword = '';
    };
  });

  onDestroy(() => authLifecycle.abortAuthenticationWork());

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    message = '';
    errors = validateInvitationAcceptance(values);
    if (Object.keys(errors).length || !token || view !== 'ready' || accept.busy)
      return;
    await accept.run(
      () =>
        authLifecycle.authenticate((signal) =>
          acceptInvitation(
            {
              token,
              display_name: values.displayName.trim(),
              password: values.password
            },
            signal
          )
        ),
      async () => {
        token = '';
        values.password = '';
        values.confirmPassword = '';
        await goto(resolve(''), { replace: true });
      },
      {
        failure: (cause) => {
          if (cause instanceof ApiProblem) {
            if (cause.problem.status === 410) {
              token = '';
              view = 'expired';
              return '';
            }
            if (
              cause.problem.type ===
              'https://openllmproxy.dev/problems/invitation_local_login_required'
            ) {
              view = 'blocked';
              return '';
            }
            errors = applyServerFieldErrors(cause, serverFields);
            if (!Object.keys(errors).length)
              return cause.problem.detail ?? cause.problem.title;
            return '';
          }
          return 'The control API could not be reached. Check the installation and try again.';
        }
      }
    );
  }
</script>

<PageTitle title="Accept invitation" />

<svelte:head>
  <meta name="referrer" content="no-referrer" />
</svelte:head>

<SetupFrame>
  {#if view === 'checking'}
    <PageHeader title="Opening invitation" />
    <Skeleton label="Opening invitation…" rows={3} />
  {:else if view === 'blocked'}
    <div role="alert">
      <PageHeader
        title="This invitation requires password sign-in"
        description="Local sign-in is disabled. Ask an owner to configure an OIDC role mapping and sign in with single sign-on, or enable local sign-in before accepting this invitation. Your invitation has not been consumed."
      />
      <div class="page-actions">
        <a class="button button-primary" href={resolve('login')}>
          Go to sign in
        </a>
        <button
          class="button button-secondary"
          type="button"
          onclick={checkPolicy}
        >
          Retry
        </button>
      </div>
    </div>
  {:else if view === 'unavailable'}
    <div role="alert">
      <PageHeader
        title="Invitation verification unavailable"
        description={message}
      />
      <div class="page-actions">
        <button
          class="button button-primary"
          type="button"
          onclick={checkPolicy}
        >
          Retry
        </button>
      </div>
    </div>
  {:else if view === 'invalid' || view === 'expired'}
    <div role="alert">
      <PageHeader
        title={view === 'invalid'
          ? 'This invitation link is incomplete'
          : 'This invitation can no longer be used'}
        description={view === 'invalid'
          ? 'Ask an installation owner for a new invitation link.'
          : 'It may be expired, revoked or already accepted. Ask an installation owner for a new link.'}
      />
      <div class="page-actions">
        <a class="button button-primary" href={resolve('login')}>
          Go to sign in
        </a>
      </div>
    </div>
  {:else}
    <PageHeader
      title="Finish creating your account"
      description="The installation owner chose your email and role."
    />

    <form novalidate onsubmit={submit}>
      {#if message || accept.error}
        <Callout tone="danger">{message || accept.error}</Callout>
      {/if}
      <FormField label="Display name" error={errors.displayName}>
        {#snippet control(attributes)}
          <input
            {...attributes}
            autocomplete="name"
            maxlength="100"
            bind:value={values.displayName}
            disabled={accept.busy}
          />
        {/snippet}
      </FormField>
      <FormField
        label="Password"
        error={errors.password}
        hint={PASSWORD_TOO_SHORT}
      >
        {#snippet control(attributes)}
          <input
            {...attributes}
            type="password"
            autocomplete="new-password"
            minlength={PASSWORD_MIN_LENGTH}
            maxlength={PASSWORD_MAX_LENGTH}
            bind:value={values.password}
            disabled={accept.busy}
          />
        {/snippet}
      </FormField>
      <FormField label="Confirm password" error={errors.confirmPassword}>
        {#snippet control(attributes)}
          <input
            {...attributes}
            type="password"
            autocomplete="new-password"
            bind:value={values.confirmPassword}
            disabled={accept.busy}
          />
        {/snippet}
      </FormField>

      <button
        class="button button-primary"
        type="submit"
        disabled={accept.busy}
        aria-busy={accept.busy}
      >
        {accept.busy ? 'Creating account…' : 'Accept invitation'}
      </button>
    </form>
  {/if}
</SetupFrame>

<style>
  form {
    display: grid;
    gap: var(--space);
  }
</style>
