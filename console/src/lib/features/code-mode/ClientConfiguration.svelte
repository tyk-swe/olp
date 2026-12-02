<script lang="ts">
  import { untrack } from 'svelte';
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import Advanced from '#lib/components/Advanced.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { errorMessage } from '#lib/management/http.js';
  import {
    getCodeClientConfiguration,
    type CodeClient,
    type CodeClientConfiguration,
    type CodeClientPlatform,
    type CodeClientSelection,
    type CodeRoute
  } from '#lib/features/code-mode/api.js';
  import { codeKeys } from './codeKeys';
  import {
    adapterLabel,
    clientLabel,
    detectClientPlatform
  } from './presentation';

  let {
    route,
    gatewayURL,
    onGatewayURLChange
  }: {
    route: CodeRoute;
    gatewayURL: string;
    onGatewayURLChange?: (value: string) => void;
  } = $props();

  const platformLabels: Record<CodeClientPlatform, string> = {
    macos: 'macOS',
    linux: 'Linux',
    windows: 'Windows (PowerShell)'
  };
  const platforms = Object.entries(platformLabels).map(([value, label]) => ({
    value,
    label
  }));

  const defaultPlatform = detectClientPlatform();
  let chosen = $state<{ revisionId: string; selection: CodeClientSelection }>();
  const selection = $derived<CodeClientSelection>(
    chosen && chosen.revisionId === route.revision_id
      ? chosen.selection
      : { platform: defaultPlatform }
  );

  let shown = $state<{
    revisionId: string;
    config: CodeClientConfiguration;
  }>();
  const ids = $derived({
    client: `code-client-${route.id}`,
    platform: `code-client-platform-${route.id}`,
    model: `code-client-model-${route.id}`,
    planModel: `code-client-plan-model-${route.id}`,
    smallModel: `code-client-small-model-${route.id}`,
    gateway: `code-gateway-url-${route.id}`
  });

  const configuration = createQuery(() => {
    const selectedRoute = route;
    const selected = selection;
    const selectedGatewayURL = gatewayURL;
    return {
      queryKey: codeKeys.configuration(
        selectedRoute.id,
        selectedRoute.revision_id,
        selectedGatewayURL,
        selected
      ),
      queryFn: ({ signal }) =>
        untrack(async () => {
          const result = await getCodeClientConfiguration(
            selectedRoute,
            selectedGatewayURL,
            selected,
            signal
          );
          shown = { revisionId: selectedRoute.revision_id, config: result };
          return result;
        })
    };
  });
  const config = $derived(configuration.data);
  const pickerConfig = $derived(
    config ??
      (shown?.revisionId === route.revision_id ? shown.config : undefined)
  );
  const codexCliCommand = $derived(
    config?.client === 'codex'
      ? `olp code-setup apply --route ${route.slug} --gateway-url ${gatewayURL}${config.model ? ` --model ${config.model}` : ''}`
      : ''
  );

  function choose(next: CodeClientSelection) {
    chosen = { revisionId: route.revision_id, selection: next };
  }

  function select(change: CodeClientSelection) {
    choose({ ...selection, ...change });
  }

  function selectClient(client: CodeClient) {
    choose({
      client,
      platform: selection.platform ?? pickerConfig?.platform ?? defaultPlatform
    });
  }
</script>

<section class="client-config" aria-label="Client configuration">
  {#if pickerConfig}
    <div class="selection" aria-busy={configuration.isFetching}>
      <div class="picker-row">
        {#if pickerConfig.supported_clients.length > 1}
          <SegmentedRadioGroup
            label="Coding client"
            name={ids.client}
            value={pickerConfig.client}
            items={pickerConfig.supported_clients.map((client) => ({
              value: client,
              label: clientLabel(client)
            }))}
            onChange={(client) => selectClient(client as CodeClient)}
          />
        {:else}
          <div class="single-client">
            <span class="label">Coding client</span>
            <span class="badge">{clientLabel(pickerConfig.client)}</span>
          </div>
        {/if}

        <SegmentedRadioGroup
          label="Operating system"
          name={ids.platform}
          value={pickerConfig.platform}
          items={platforms}
          onChange={(platform) =>
            select({ platform: platform as CodeClientPlatform })}
        />
      </div>

      <div class="model-grid">
        <div class="form-field">
          <label for={ids.model}>Model</label>
          <select
            id={ids.model}
            value={pickerConfig.model}
            onchange={(event) => select({ model: event.currentTarget.value })}
          >
            {#each pickerConfig.native_models as model (model)}
              <option value={model}>{model}</option>
            {/each}
          </select>
        </div>

        {#if pickerConfig.plan_model != null && pickerConfig.native_models.length > 1}
          <div class="form-field">
            <label for={ids.planModel}>Planning model</label>
            <select
              id={ids.planModel}
              value={pickerConfig.plan_model}
              onchange={(event) =>
                select({ plan_model: event.currentTarget.value })}
            >
              {#each pickerConfig.native_models as model (model)}
                <option value={model}>{model}</option>
              {/each}
            </select>
          </div>
        {/if}

        {#if pickerConfig.small_model != null && pickerConfig.native_models.length > 1}
          <div class="form-field">
            <label for={ids.smallModel}>Background model</label>
            <select
              id={ids.smallModel}
              value={pickerConfig.small_model}
              onchange={(event) =>
                select({ small_model: event.currentTarget.value })}
            >
              {#each pickerConfig.native_models as model (model)}
                <option value={model}>{model}</option>
              {/each}
            </select>
          </div>
        {/if}
      </div>
    </div>
  {/if}

  {#if configuration.isError}
    <Callout tone="danger">
      {errorMessage(configuration.error)}
      {#snippet actions()}
        <button
          class="button button-secondary button-sm"
          type="button"
          onclick={() => configuration.refetch()}
        >
          Retry
        </button>
        {#if chosen}
          <button
            type="button"
            class="button button-quiet button-sm"
            onclick={() => (chosen = undefined)}
          >
            Reset choices
          </button>
        {/if}
      {/snippet}
    </Callout>
  {:else if !config}
    <Skeleton label="Generating client setup…" rows={4} />
  {:else}
    <div class="meta-bar">
      <div class="badges">
        {#each config.adapters as adapter (adapter)}
          <span class="badge">{adapterLabel(adapter)}</span>
        {/each}
        {#if config.paid_models?.length}
          <span class="badge">Paid API</span>
        {/if}
      </div>
      <code class="base-url">{config.base_url}</code>
    </div>

    <div class="key-note">
      <span>
        Set <code>OLP_API_KEY</code> in your shell to an authorized project key
        (<a href={resolve('keys')}>Manage API keys</a>). Never use an upstream
        subscription token.
      </span>
    </div>

    {#if codexCliCommand}
      <div class="code-panel">
        <div class="code-header">
          <span>Quick apply with OLP CLI</span>
          <CopyButton
            value={codexCliCommand}
            label="Copy command"
            copiedLabel="Copied"
          />
        </div>
        <pre><code>{codexCliCommand}</code></pre>
      </div>
    {/if}

    <div class="code-panel">
      <div class="code-header">
        <span>
          {config.file
            ? `${config.file} (${config.format.toUpperCase()})`
            : `Shell environment (${config.format.toUpperCase()})`}
        </span>
        <CopyButton
          value={config.configuration}
          label="Copy"
          copiedLabel="Copied"
        />
      </div>
      <pre><code>{config.configuration}</code></pre>
    </div>

    {#each config.additional_files ?? [] as file (file.file)}
      <div class="code-panel">
        <div class="code-header">
          <span>{file.file} ({file.format.toUpperCase()})</span>
          <CopyButton
            value={file.configuration}
            label={`Copy ${file.file}`}
            copiedLabel="Copied"
          />
        </div>
        <pre><code>{file.configuration}</code></pre>
      </div>
    {/each}

    <p class="section-help">
      {config.file
        ? `Merge into ${config.file} to preserve existing tools and settings.`
        : 'Source these variables in your shell before starting the client.'}
    </p>

    {#if config.instructions || config.qualification_gaps.length}
      <Advanced label="Compatibility & qualification notes">
        {#if config.instructions}
          <p class="section-help">{config.instructions}</p>
        {/if}
        {#if config.qualification_gaps.length}
          <ul class="notes-list">
            {#each config.qualification_gaps as gap (gap)}
              <li>{gap}</li>
            {/each}
          </ul>
        {/if}
      </Advanced>
    {/if}
  {/if}

  {#if onGatewayURLChange}
    <Advanced label="Gateway address" open={configuration.isError}>
      <div class="form-field">
        <label for={ids.gateway}>Public gateway URL</label>
        <input
          id={ids.gateway}
          type="url"
          value={gatewayURL}
          onchange={(event) => onGatewayURLChange(event.currentTarget.value)}
        />
        <small>
          Override when clients reach the gateway at a different origin than
          this console.
        </small>
      </div>
    </Advanced>
  {/if}
</section>

<style>
  .client-config,
  .selection {
    display: grid;
    gap: 1rem;
  }

  .picker-row {
    display: flex;
    flex-wrap: wrap;
    align-items: end;
    gap: 1rem 1.5rem;
  }

  .single-client {
    display: grid;
    gap: 0.35rem;
    justify-items: start;
  }

  .single-client .label {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    font-weight: 500;
  }

  .model-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr));
    gap: 0.75rem;
  }

  .meta-bar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    padding: 0.625rem 0.875rem;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-field);
    background: var(--surface);
  }

  .badges {
    display: flex;
    flex-wrap: wrap;
    gap: 0.35rem;
  }

  .base-url {
    font-size: var(--text-caption);
    color: var(--foreground-muted);
    overflow-wrap: anywhere;
  }

  .key-note {
    font-size: var(--text-body-sm);
    color: var(--foreground-muted);
  }

  .code-panel {
    overflow: hidden;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--code-bg);
  }

  .code-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
    padding: 0.5rem 0.75rem;
    border-bottom: 1px solid var(--border-hairline);
    background: var(--surface);
    font-size: var(--text-caption);
    font-weight: 500;
  }

  pre {
    margin: 0;
    padding: 0.875rem;
    max-height: 24rem;
    overflow: auto;
    font-family: var(--font-mono);
    font-size: var(--text-control-sm);
    line-height: 1.5;
  }

  .notes-list {
    display: grid;
    gap: 0.35rem;
    padding-left: 1.25rem;
    list-style: disc;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
</style>
