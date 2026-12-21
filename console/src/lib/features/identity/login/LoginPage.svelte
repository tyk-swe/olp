<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Button from '#lib/components/Button.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { beginSAMLLogin } from '../saml/api';
  import { goto } from '$app/navigation';
  import { page } from '$app/state';
  import { onDestroy } from 'svelte';
  import { beginOidcLogin } from '#lib/session/api.js';
  import { login as passwordLogin } from '#lib/session/authentication.js';
  import { oidcFailureMessage } from '#lib/features/identity/login/oidcFailure.js';
  import Callout from '#lib/components/Callout.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { validated } from '#lib/editing/validation.js';
  import { createQuery } from '@tanstack/svelte-query';
  import { serviceCapabilitiesQuery } from '#lib/session/serviceCapabilities.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import { authLifecycle } from '#lib/session/lifecycle.js';
  import { relativeReturnTo } from '#lib/session/relativeReturnTo.js';
  import SetupFrame from '#lib/shell/SetupFrame.svelte';
  type LoginField = 'email' | 'password';

  function validateLogin(email: string, password: string) {
    const trimmed = email.trim();
    return validated<{ email: string; password: string }, LoginField>(
      { ...(trimmed ? {} : { email: 'Enter your email.' }), ...(password ? {} : { password: 'Enter your password.' }) },
      () => ({ email: trimmed, password })
    );
  }

  let email = $state('');
  let password = $state('');
  const login = useAction<LoginField>(undefined, 'authentication');
  const busy = $derived(login.key === 'password');
  const ssoBusy = $derived(login.key === 'sso');
  const samlBusy = $derived(login.key === 'saml');
  const options = createQuery(() => serviceCapabilitiesQuery);
  const capabilities = $derived(options.data);
  const oidcError = $derived(oidcFailureMessage(page.url.searchParams.get('oidc_error')));
  const publicAuthController = new AbortController();
  const sessionExpired = $derived(page.url.searchParams.get('reason') === 'expired');

  function destination() {
    return relativeReturnTo(page.url.searchParams.get('return_to'), page.url.origin);
  }

  function oidcHref() {
    return `/api/v1/oidc/login?return_to=${encodeURIComponent(destination())}`;
  }

  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    if (login.busy) return;
    const checked = validateLogin(email, password);
    if (!login.check(checked)) return focusFormError(form);
    await login.run(
      () => authLifecycle.authenticate((signal) => passwordLogin(checked.value.email, checked.value.password, signal)),
      async () => {
        // eslint-disable-next-line svelte/no-navigation-without-resolve -- destination() validates local paths and rejects login loops.
        await goto(destination(), { replace: true, refreshAll: true });
      },
      { key: 'password', fallback: 'The control API could not be reached.' }
    );
  }

  async function beginSso(event: MouseEvent) {
    event.preventDefault();
    if (login.busy || !capabilities?.oidc_login_enabled) return;
    await login.run(
      () => beginOidcLogin(destination(), publicAuthController.signal),
      (authorizationUrl) => {
        window.location.assign(authorizationUrl);
      },
      { key: 'sso', fallback: 'Single sign-on could not be started.' }
    );
  }

  async function samlLogin() {
    if (login.busy) return;
    await login.run(
      () => beginSAMLLogin(destination(), publicAuthController.signal),
      (authorizationUrl) => {
        window.location.assign(authorizationUrl);
      },
      { key: 'saml', fallback: 'SAML sign-in could not be started.' }
    );
  }
  onDestroy(() => {
    publicAuthController.abort();
    authLifecycle.abortAuthenticationWork();
  });
</script>

<PageTitle title="Sign in" />

<SetupFrame>
  <PageHeader title="Sign in" />

  <div class="sign-in">
    {#if sessionExpired}
      <Callout tone="warning">Your session ended. Sign in to continue.</Callout>
    {/if}

    {#if oidcError}<Callout tone="danger">{oidcError}</Callout>{/if}

    <FormErrorSummary message={login.error} />

    {#if options.isPending}
      <Skeleton label="Loading sign-in options…" rows={3} />
    {:else if options.isLoadingError}
      <Callout tone="danger">
        Sign-in options could not be loaded. {errorMessage(options.error, '')}
        {#snippet actions()}<Button small onclick={() => options.refetch()}>Retry</Button>{/snippet}
      </Callout>
    {/if}

    {#if capabilities}
      {#if capabilities.local_login_enabled}
        <form onsubmit={submit} novalidate>
          <InputField
            label="Email"
            error={login.fieldErrors.email}
            type="email"
            autocomplete="username"
            bind:value={email}
            disabled={login.busy}
          />
          <InputField
            label="Password"
            error={login.fieldErrors.password}
            type="password"
            autocomplete="current-password"
            bind:value={password}
            disabled={login.busy}
          />
          <Button variant="primary" type="submit" disabled={login.busy} aria-busy={busy}>
            {busy ? 'Signing in…' : 'Sign in'}
          </Button>
        </form>
      {/if}

      {#if capabilities.local_login_enabled && (capabilities.oidc_login_enabled || capabilities.saml_login_enabled)}
        <div class="divider"><span>or</span></div>
      {/if}

      {#if capabilities.oidc_login_enabled}
        <a
          class={['button', capabilities.local_login_enabled ? 'button-secondary' : 'button-primary']}
          href={oidcHref()}
          data-sveltekit-reload
          aria-disabled={login.busy}
          aria-busy={ssoBusy}
          onclick={beginSso}
        >
          {ssoBusy ? 'Starting single sign-on…' : 'Continue with single sign-on'}
        </a>
      {:else if !capabilities.local_login_enabled && !capabilities.saml_login_enabled}
        <Callout tone="danger">No sign-in method is currently available.</Callout>
      {/if}

      {#if capabilities.saml_login_enabled}
        <Button
          variant={capabilities.local_login_enabled || capabilities.oidc_login_enabled ? 'secondary' : 'primary'}
          disabled={login.busy}
          aria-busy={samlBusy}
          onclick={samlLogin}
        >
          Continue with SAML
        </Button>
      {/if}
    {/if}
  </div>
</SetupFrame>

<style>
  .sign-in,
  form {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--space);
  }

  .divider {
    display: flex;
    align-items: center;
    gap: 0.75rem;
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }

  .divider::before,
  .divider::after {
    height: 1px;
    flex: 1;
    background: var(--border);
    content: '';
  }
</style>
