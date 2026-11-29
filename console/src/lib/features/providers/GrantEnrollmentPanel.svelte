<script lang="ts">
  import CopyButton from '#lib/components/CopyButton.svelte';
  import { formatDate } from '#lib/format.js';
  import type { GrantEnrollment } from './grants';

  let {
    enrollment,
    profileId,
    input = $bindable(),
    busy,
    onContinue,
    onPoll,
    onCancel
  }: {
    enrollment: GrantEnrollment;
    profileId?: string;
    input: string;
    busy: string;
    onContinue: () => void | Promise<void>;
    /** Asks where a device authorization stands; returns the seconds to wait
     * before asking again, or null once the enrollment ended. */
    onPoll: () => Promise<number | null>;
    onCancel: () => void | Promise<void>;
  } = $props();

  const device = $derived(enrollment.device);
  const secret = $derived(enrollment.input === 'secret');
  const oauthSecret = $derived(
    secret && profileId === 'antigravity-subscription'
  );

  // Status requests drive a device authorization's polling: each waits the
  // interval OLP last reported, and none follows once the enrollment ended or
  // the panel is gone.
  $effect(() => {
    if (!device) return;
    let stopped = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const wait = (seconds: number) => {
      timer = setTimeout(async () => {
        const next = await onPoll();
        if (!stopped && next !== null) wait(next);
      }, seconds * 1000);
    };
    wait(device.interval);
    return () => {
      stopped = true;
      clearTimeout(timer);
    };
  });

  function submit(event: SubmitEvent) {
    event.preventDefault();
    void onContinue();
  }
</script>

<section class="card grant" aria-labelledby="grant-enrollment-heading">
  <h2 id="grant-enrollment-heading">
    {secret && !oauthSecret ? 'Issue an upstream API key' : 'Sign in upstream'}
  </h2>
  {#if device}
    <ol>
      <li>
        <p>
          Open the verification page on any device and sign in to the upstream
          account this provider should use.
        </p>
        <div class="authorization">
          <code>{device.verification_url}</code>
          <a
            class="button button-secondary button-sm"
            href={device.verification_url}
            target="_blank"
            rel="noreferrer noopener"
          >
            Open verification page
          </a>
          <CopyButton
            value={device.verification_url}
            ariaLabel="Copy verification URL"
          />
        </div>
      </li>
      <li>
        <p>Enter this code there and approve the device.</p>
        <div class="authorization">
          <code class="user-code">{device.user_code}</code>
          <CopyButton value={device.user_code} ariaLabel="Copy user code" />
        </div>
      </li>
    </ol>
    <p class="section-help" role="status">
      Waiting for upstream approval until {formatDate(enrollment.expires_at)}.
      OLP continues on its own.
    </p>
    <div class="form-actions">
      <button
        class="button button-secondary"
        type="button"
        disabled={Boolean(busy)}
        onclick={() => onCancel()}
      >
        Cancel sign-in
      </button>
    </div>
  {:else}
    <ol>
      <li>
        <p>
          {#if secret && !oauthSecret}
            Open the vendor's API key page, sign in to the upstream account this
            provider should use, and create an API key.
          {:else}
            Open the plugin's authorization page and sign in to the upstream
            account this provider should use.
          {/if}
        </p>
        <div class="authorization">
          <code>{enrollment.authorization_url}</code>
          <a
            class="button button-secondary button-sm"
            href={enrollment.authorization_url}
            target="_blank"
            rel="noreferrer noopener"
          >
            {secret && !oauthSecret
              ? 'Open API key page'
              : 'Open authorization page'}
          </a>
          <CopyButton
            value={enrollment.authorization_url ?? ''}
            ariaLabel="Copy authorization URL"
          />
        </div>
      </li>
      <li>
        <form onsubmit={submit} aria-busy={busy === 'grant'}>
          <div class="form-field">
            {#if secret}
              <label for="grant-input">
                {oauthSecret
                  ? 'Paste callback and OAuth client secret as JSON'
                  : 'Paste the API key the vendor issued'}
              </label><input
                id="grant-input"
                type="password"
                aria-describedby="grant-input-help"
                autocomplete="off"
                spellcheck="false"
                bind:value={input}
                required
              /><small id="grant-input-help">
                {#if oauthSecret}
                  Paste JSON with <code>callback_url</code> and
                  <code>client_secret</code> fields, using the desktop OAuth
                  secret from your operator. The callback page may fail to load
                  because OLP opens no local listener. OLP encrypts the secret
                  and refresh authorization, so keep the secret out of provider
                  options. Continue before {formatDate(enrollment.expires_at)}.
                {:else}
                  OLP encrypts the key and never shows it again, and developers
                  receive only OLP keys. A different key is a different account.
                  Continue before {formatDate(enrollment.expires_at)}.
                {/if}
              </small>
            {:else}
              <label for="grant-input">
                Paste back the callback URL or code the upstream returned
              </label><input
                id="grant-input"
                aria-describedby="grant-input-help"
                autocomplete="off"
                spellcheck="false"
                bind:value={input}
                required
              /><small id="grant-input-help">
                If the callback page does not load, copy its URL from the
                address bar, or copy the code the upstream shows. Each sign-in
                works once and expires {formatDate(enrollment.expires_at)}.
              </small>
            {/if}
          </div>
          <div class="form-actions">
            <button
              class="button button-primary"
              type="submit"
              aria-busy={busy === 'grant'}
              disabled={Boolean(busy)}
            >
              {busy === 'grant'
                ? secret
                  ? 'Enrolling the key…'
                  : 'Enrolling the grant…'
                : 'Continue'}
            </button>
            <button
              class="button button-secondary"
              type="button"
              disabled={Boolean(busy)}
              onclick={() => onCancel()}
            >
              {secret ? 'Cancel enrollment' : 'Cancel sign-in'}
            </button>
          </div>
        </form>
      </li>
    </ol>
  {/if}
</section>

<style>
  .grant,
  ol,
  form {
    display: grid;
    gap: var(--space);
  }

  .grant {
    padding: var(--pad-card);
  }

  ol {
    padding-left: 1.25rem;
    list-style: decimal;
  }

  li > p {
    margin-bottom: var(--space-tight);
  }

  .authorization {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-tight);
  }

  .authorization code {
    flex: 1 1 100%;
    padding: 0.625rem 0.75rem;
    border-radius: var(--radius-field);
    background: var(--code-bg);
    color: var(--code-foreground);
    font-size: var(--text-control-sm);
    overflow-wrap: anywhere;
  }

  .authorization code.user-code {
    flex: 0 1 auto;
    font-size: var(--text-heading);
    font-weight: 600;
    letter-spacing: 0.08em;
  }
</style>
