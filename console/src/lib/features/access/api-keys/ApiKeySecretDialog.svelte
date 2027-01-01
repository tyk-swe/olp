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
  import MCPConnectPanel from '#lib/features/agents/MCPConnectPanel.svelte';
  import ConnectQuickstart from './ConnectQuickstart.svelte';
  import {
    sdkLabel,
    sdkSnippet,
    targetsForExamples,
    testSdkRequest,
    type SnippetOption,
    type SnippetTarget
  } from '#lib/features/access/api-keys/sdkExamples.js';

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

  let chosenTarget = $state<SnippetTarget | undefined>(undefined);
  let endpoint = $state(typeof window !== 'undefined' ? window.location.origin : '');
  let testState = $state<'idle' | 'running' | 'passed' | 'failed'>('idle');
  let testMessage = $state('');
  // Each connection test claims a run number; switching SDK or starting a new
  // test makes an in-flight result stale so it cannot overwrite the new tab.
  let testRun = 0;
  const canTest = $derived(!policy.paused_at && policy.scopes?.includes('inference') === true);
  const hasTools = $derived(!policy.paused_at && policy.scopes?.includes('tools') === true);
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
  const options = $derived(example ? targetsForExamples(example.sdks) : []);
  const activeOption = $derived(options.find((option) => option.target === chosenTarget) ?? options[0]);
  const sdk = $derived(activeOption?.example);
  const snippet = $derived(
    example && activeOption
      ? sdkSnippet(activeOption.example, secret.secret, endpoint, example.route, activeOption.target)
      : ''
  );
  const currentExample = $derived(example && sdk ? `${example.route}:${sdk.sdk}:${sdk.method}` : '');
  let testedExample = $state('');
  const testingCurrent = $derived(testedExample === currentExample && testState === 'running');
  const showSetupHandoff = $derived(
    context === 'created' && (setupInProgress || testState === 'passed') && (canReturnOverview || canOpenPlayground)
  );

  onMount(() => {
    endpoint = window.location.origin;
  });

  function selectTarget(option: SnippetOption) {
    chosenTarget = option.target;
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
      {#if policy.paused_at}
        <p class="muted">Resume this key before sending gateway requests.</p>
      {:else if !canTest && !hasTools}
        <p class="muted">This key needs the inference or tools scope to send gateway requests.</p>
      {:else}
        {#if canTest}
          {#if example && activeOption}
            <ConnectQuickstart
              heading="Test with a vendor SDK"
              route={example.route}
              sdks={example.sdks}
              secret={secret.secret}
              {endpoint}
              bind:target={chosenTarget}
              showCopyButton={false}
              onSelect={selectTarget}
            />
            {#if testMessage && testedExample === currentExample}
              <Callout tone={testState === 'failed' ? 'danger' : 'success'}>
                {testMessage}
              </Callout>
            {/if}
          {:else if loadingExample}
            <p class="muted" role="status">Finding an SDK example…</p>
          {:else}
            <p class="muted">No compatible route is available for a connection test with this key.</p>
          {/if}
        {/if}
        {#if hasTools}
          {#if policy.allowed_toolsets?.length}
            <MCPConnectPanel secret={secret.secret} {endpoint} />
          {:else}
            <p class="muted">To connect MCP clients, add a toolset to this key's Allowed published toolsets.</p>
          {/if}
        {/if}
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

  p {
    margin: 0;
  }

  .form-actions {
    justify-content: flex-end;
  }
</style>
