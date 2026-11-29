<script lang="ts">
  import { formatDate } from '#lib/format.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  const services = useServiceCapabilities();
  import { routeQueries } from '#lib/domain/routes/queries.js';

  import { onMount } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { readResult } from '#lib/editing/result.js';
  import type { ApiKeySecret } from '#lib/features/access/api-keys/api.js';
  import Callout from '#lib/components/Callout.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import SecretDialog from '#lib/components/SecretDialog.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import {
    SDK_OPTIONS,
    sdkLabel,
    sdkSnippet,
    testSdkRequest,
    type ApiKeySdk
  } from '#lib/features/access/api-keys/sdkExamples.js';

  let {
    secret,
    context,
    preferredRoute,
    onClose
  }: {
    secret: ApiKeySecret;
    context: 'created' | 'rotated';
    preferredRoute?: string;
    onClose: () => void;
  } = $props();

  const SDK_TABS: Record<ApiKeySdk, string> = {
    openai: 'OpenAI Python',
    anthropic: 'Anthropic TS',
    gemini: 'Gemini TS'
  };
  const sdkItems = SDK_OPTIONS.map((option) => ({
    value: option,
    label: SDK_TABS[option]
  }));

  let sdk = $state<ApiKeySdk>('openai');
  let endpoint = $state('');
  let testState = $state<'idle' | 'running' | 'passed' | 'failed'>('idle');
  let testMessage = $state('');
  // Each connection test claims a run number; switching SDK or starting a new
  // test makes an in-flight result stale so it cannot overwrite the new tab.
  let testRun = 0;
  const routes = createQuery(() => ({
    ...routeQueries.all(),
    enabled: services.gatewayAvailable
  }));
  const routeSlug = $derived(
    preferredRoute ?? routes.data?.[0]?.slug ?? 'default'
  );
  const snippet = $derived(sdkSnippet(sdk, secret.secret, endpoint, routeSlug));

  onMount(() => {
    endpoint = window.location.origin;
  });

  function selectSdk(value: string) {
    const option = SDK_OPTIONS.find((candidate) => candidate === value);
    if (!option) return;
    sdk = option;
    testRun += 1;
    testState = 'idle';
    testMessage = '';
  }

  async function testGeneratedKey() {
    const run = ++testRun;
    const tested = sdk;
    const route = routeSlug;
    testState = 'running';
    testMessage = '';
    const result = await readResult(() =>
      testSdkRequest(tested, secret.secret, route)
    );
    if (run !== testRun) return;
    if (result.ok) {
      testState = 'passed';
      testMessage = `${sdkLabel(tested)} request succeeded through route ${route}.`;
      return;
    }
    testState = 'failed';
    testMessage = errorMessage(result.error, 'The generated key test failed.');
  }
</script>

<SecretDialog
  title="Copy this secret now."
  description={context === 'created'
    ? 'Your new proxy key is shown once. It cannot be retrieved after this panel closes.'
    : 'Your rotated proxy key is shown once. It cannot be retrieved after this panel closes.'}
  size="wide"
  {onClose}
>
  {#snippet children(close)}
    <div class="body">
      <div class="secret-row">
        <code class="code-block">{secret.secret}</code>
        <CopyButton value={secret.secret} label="Copy key" />
      </div>
      {#if 'overlap_expires_at' in secret && secret.overlap_expires_at}<p
          class="section-help"
        >
          The previous secret remains valid until {formatDate(
            secret.overlap_expires_at
          )}.
        </p>{/if}
      {#if services.gatewayAvailable}
        <div class="snippet-heading">
          <h3>Test with a vendor SDK</h3>
          <p class="section-help">Route slugs are sent as the model.</p>
        </div>
        <SegmentedRadioGroup
          label="SDK language"
          name="api-key-sdk"
          value={sdk}
          items={sdkItems}
          onChange={selectSdk}
        />
        <!-- svelte-ignore a11y_no_noninteractive_tabindex (Keyboard focus enables scrolling the complete snippet.) -->
        <pre
          class="code-block"
          tabindex="0"
          aria-label="{SDK_TABS[sdk]} example"><code>{snippet}</code></pre>
        {#if testMessage}
          <Callout tone={testState === 'failed' ? 'danger' : 'success'}>
            {testMessage}
          </Callout>
        {/if}
      {:else}
        <p class="muted">
          The key is saved. Gateway requests are not available on this
          installation yet.
        </p>
      {/if}
      <div class="form-actions">
        {#if services.gatewayAvailable}
          <CopyButton
            value={snippet}
            label="Copy snippet"
            copiedLabel="Snippet copied"
            class="button button-quiet"
          />
          <button
            class="button button-secondary"
            type="button"
            onclick={testGeneratedKey}
            disabled={testState === 'running'}
            aria-busy={testState === 'running'}
          >
            {testState === 'running' ? 'Testing…' : 'Run connection test'}
          </button>
        {/if}
        <button
          class="button button-primary"
          type="button"
          data-autofocus
          onclick={close}
        >
          I have saved the key
        </button>
      </div>
    </div>
  {/snippet}
</SecretDialog>

<style>
  .body {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--space);
  }

  .secret-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-tight);
  }

  .secret-row code {
    min-width: 0;
    flex: 1 1 16rem;
  }

  h3,
  p {
    margin: 0;
  }

  h3 {
    font-size: var(--text-body);
    font-weight: 600;
  }

  pre {
    margin: 0;
  }

  .form-actions {
    justify-content: flex-end;
  }
</style>
