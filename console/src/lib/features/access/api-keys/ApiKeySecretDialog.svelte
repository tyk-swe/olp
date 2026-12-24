<script module lang="ts">
  export type SecretDialogDestination = 'keys' | 'overview' | 'playground';
</script>

<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import { formatDate } from '#lib/format.js';
  import { routeQueries } from '#lib/domain/routes/api.js';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { markFirstRequestVerified } from '#lib/features/overview/setupVerification.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { selectConnectionExample, type ConnectionPolicy } from './connectionExample';

  import { onMount } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { readResult } from '#lib/editing/result.js';
  import type { ApiKeySecret } from '#lib/features/access/api-keys/api.js';
  import Callout from '#lib/components/Callout.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import SecretDialog from '#lib/components/SecretDialog.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import { sdkLabel, sdkSnippet, testSdkRequest, type ApiKeySdk } from '#lib/features/access/api-keys/sdkExamples.js';

  let {
    secret,
    context,
    policy,
    setupInProgress = false,
    onClose
  }: {
    secret: ApiKeySecret;
    context: 'created' | 'rotated';
    policy: ConnectionPolicy;
    setupInProgress?: boolean;
    onClose: (destination?: SecretDialogDestination, routeSlug?: string) => void;
  } = $props();

  const access = useRole();
  const canReturnOverview = $derived(access.allows('GET /api/v1/overview'));
  const canOpenPlayground = $derived(access.allows('POST /api/v1/playground'));
  let closeDestination: SecretDialogDestination = 'keys';
  let closeRouteSlug: string | undefined;

  const SDK_TABS: Record<ApiKeySdk, string> = {
    openai: 'OpenAI Python',
    anthropic: 'Anthropic TS',
    gemini: 'Gemini TS'
  };
  let chosenSdk = $state<ApiKeySdk>('openai');
  let endpoint = $state('');
  let testState = $state<'idle' | 'running' | 'passed' | 'failed'>('idle');
  let testMessage = $state('');
  // Each connection test claims a run number; switching SDK or starting a new
  // test makes an in-flight result stale so it cannot overwrite the new tab.
  let testRun = 0;
  const canTest = $derived(!policy.paused_at && policy.scopes?.includes('inference') === true);
  const routes = createQuery(() => ({ ...routeQueries.all(), enabled: canTest }));
  const groupLookup = $derived(!!policy.project_id && !!policy.allowed_route_groups?.length);
  const groups = createQuery(() => ({
    ...projectQueries.routeGroups(policy.project_id ?? ''),
    enabled: canTest && groupLookup
  }));
  const catalog = createQuery(() => ({ ...routeQueries.catalog(), enabled: canTest }));
  const example = $derived(
    canTest ? selectConnectionExample(policy, routes.data ?? [], groups.data?.groups, catalog.data) : undefined
  );
  const loadingExample = $derived(
    canTest && (routes.isPending || (groupLookup && groups.isPending) || catalog.isPending)
  );
  const sdk = $derived(example?.sdks.find(({ sdk }) => sdk === chosenSdk) ?? example?.sdks[0]);
  const sdkItems = $derived((example?.sdks ?? []).map(({ sdk }) => ({ value: sdk, label: SDK_TABS[sdk] })));
  const snippet = $derived(example && sdk ? sdkSnippet(sdk, secret.secret, endpoint, example.route) : '');
  const currentExample = $derived(example && sdk ? `${example.route}:${sdk.sdk}:${sdk.method}` : '');
  let testedExample = $state('');
  const testingCurrent = $derived(testedExample === currentExample && testState === 'running');
  const showSetupHandoff = $derived(
    context === 'created' && (setupInProgress || testState === 'passed') && (canReturnOverview || canOpenPlayground)
  );

  onMount(() => {
    endpoint = window.location.origin;
  });

  function selectSdk(value: string) {
    const option = example?.sdks.find(({ sdk }) => sdk === value);
    if (!option) return;
    chosenSdk = option.sdk;
    testRun += 1;
    testState = 'idle';
    testMessage = '';
  }

  async function testGeneratedKey() {
    if (!example || !sdk) return;
    const run = ++testRun;
    const tested = sdk;
    const { route } = example;
    testedExample = currentExample;
    testState = 'running';
    testMessage = '';
    const result = await readResult(() => testSdkRequest(tested, secret.secret, route));
    if (run !== testRun) return;
    if (result.ok) {
      testState = 'passed';
      testMessage = `${sdkLabel(tested.sdk)} request succeeded through route ${route}.`;
      markFirstRequestVerified();
      return;
    }
    testState = 'failed';
    testMessage = errorMessage(result.error, 'The generated key test failed.');
  }

  function confirmAndClose(close: () => void, destination: SecretDialogDestination = 'keys') {
    closeDestination = destination;
    closeRouteSlug = destination === 'playground' ? example?.route : undefined;
    close();
  }

  function handleDialogClose() {
    const destination = closeDestination;
    const routeSlug = closeRouteSlug;
    closeDestination = 'keys';
    closeRouteSlug = undefined;
    onClose(destination, routeSlug);
  }
</script>

<SecretDialog
  title="Copy this secret now."
  description={context === 'created'
    ? 'Your new proxy key is shown once. It cannot be retrieved after this panel closes.'
    : 'Your rotated proxy key is shown once. It cannot be retrieved after this panel closes.'}
  size="wide"
  onClose={handleDialogClose}
>
  {#snippet children(close)}
    <div class="body">
      <div class="secret-row">
        <code class="code-block">{secret.secret}</code>
        <CopyButton value={secret.secret} label="Copy key" autofocus />
      </div>
      {#if 'overlap_expires_at' in secret && secret.overlap_expires_at}<p class="section-help">
          The previous secret remains valid until {formatDate(secret.overlap_expires_at)}.
        </p>{/if}
      {#if example && sdk}
        <div class="snippet-heading">
          <h3>Test with a vendor SDK</h3>
        </div>
        {#if sdkItems.length > 1}
          <SegmentedRadioGroup
            label="SDK language"
            name="api-key-sdk"
            value={sdk.sdk}
            items={sdkItems}
            onChange={selectSdk}
          />
        {/if}
        <!-- svelte-ignore a11y_no_noninteractive_tabindex (Keyboard focus enables scrolling the complete snippet.) -->
        <pre class="code-block" tabindex="0" aria-label="{SDK_TABS[sdk.sdk]} example"><code>{snippet}</code></pre>
        {#if testMessage && testedExample === currentExample}
          <Callout tone={testState === 'failed' ? 'danger' : 'success'}>
            {testMessage}
          </Callout>
        {/if}
      {:else if policy.paused_at}
        <p class="muted">Resume this key before sending gateway requests.</p>
      {:else if !policy.scopes?.includes('inference')}
        <p class="muted">This key needs the inference scope to run a connection test.</p>
      {:else if loadingExample}
        <p class="muted" role="status">Finding an SDK example…</p>
      {:else}
        <p class="muted">No compatible route is available for a connection test with this key.</p>
      {/if}
      {#if showSetupHandoff}
        <p class="section-help handoff-note">Once you have saved this key, return to Overview or open Playground.</p>
      {/if}
      <div class="form-actions">
        {#if example && sdk}
          <CopyButton value={snippet} label="Copy snippet" copiedLabel="Snippet copied" class="button button-quiet" />
          <Button busy={testingCurrent} onclick={testGeneratedKey}>
            {testingCurrent ? 'Testing…' : 'Run connection test'}
          </Button>
        {/if}
        {#if showSetupHandoff}
          {#if canOpenPlayground}
            <Button variant="secondary" onclick={() => confirmAndClose(close, 'playground')}>Open Playground</Button>
          {/if}
          {#if canReturnOverview}
            <Button
              variant={testState === 'passed' ? 'primary' : 'secondary'}
              onclick={() => confirmAndClose(close, 'overview')}
            >
              Return to Overview
            </Button>
          {/if}
        {/if}
        <Button
          variant={showSetupHandoff && testState === 'passed' && canReturnOverview ? 'secondary' : 'primary'}
          onclick={() => confirmAndClose(close, 'keys')}
        >
          I have saved the key
        </Button>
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
