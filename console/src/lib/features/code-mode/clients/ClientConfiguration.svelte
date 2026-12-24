<script lang="ts">
  import { untrack } from 'svelte';
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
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
  import { codeKeys } from '#lib/features/code-mode/api.js';
  import { adapterLabel, clientLabel, detectClientPlatform } from '#lib/features/code-mode/presentation.js';

  let {
    route,
    preferredClient,
    gatewayURL,
    onGatewayURLChange
  }: {
    route: CodeRoute;
    preferredClient?: CodeClient;
    gatewayURL: string;
    onGatewayURLChange?: (value: string) => void;
  } = $props();

  const platformLabels: Record<CodeClientPlatform, string> = {
    macos: 'macOS',
    linux: 'Linux',
    windows: 'Windows (PowerShell)'
  };
  const platforms = Object.entries(platformLabels).map(([value, label]) => ({ value, label }));

  const defaultPlatform = detectClientPlatform();
  let chosen = $state<{ revisionId: string; selection: CodeClientSelection }>();
  const selection = $derived<CodeClientSelection>(
    chosen && chosen.revisionId === route.revision_id
      ? chosen.selection
      : { client: preferredClient, platform: defaultPlatform }
  );

  let shown = $state<{ revisionId: string; config: CodeClientConfiguration }>();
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
      queryKey: codeKeys.configuration(selectedRoute.id, selectedRoute.revision_id, selectedGatewayURL, selected),
      queryFn: ({ signal }) =>
        untrack(async () => {
          const result = await getCodeClientConfiguration(selectedRoute, selectedGatewayURL, selected, signal);
          shown = { revisionId: selectedRoute.revision_id, config: result };
          return result;
        })
    };
  });
  const config = $derived(configuration.data);
  const pickerConfig = $derived(config ?? (shown?.revisionId === route.revision_id ? shown.config : undefined));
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
    choose({ client, platform: selection.platform ?? pickerConfig?.platform ?? defaultPlatform });
  }
</script>

<section class="client-config stack" aria-label="Client configuration">
  {#if pickerConfig}
    <div class="selection stack" aria-busy={configuration.isFetching}>
      <div class="picker-row">
        {#if pickerConfig.supported_clients.length > 1}
          <SegmentedRadioGroup
            label="Coding client"
            name={ids.client}
            value={pickerConfig.client}
            items={pickerConfig.supported_clients.map((client) => ({ value: client, label: clientLabel(client) }))}
            onChange={(client) => selectClient(client as CodeClient)}
          />
        {:else}
          <div class="single-client">
            <span class="label">Coding client</span>
            <strong>{clientLabel(pickerConfig.client)}</strong>
          </div>
        {/if}

        <SegmentedRadioGroup
          label="Operating system"
          name={ids.platform}
          value={pickerConfig.platform}
          items={platforms}
          onChange={(platform) => select({ platform: platform as CodeClientPlatform })}
        />
      </div>

      <div class="model-grid">
        <SelectField
          label="Model"
          value={pickerConfig.model}
          onchange={(event) => select({ model: event.currentTarget.value })}
          options={pickerConfig.native_models.map((model) => ({ value: model, label: model }))}
        />

        {#if pickerConfig.plan_model != null && pickerConfig.native_models.length > 1}
          <SelectField
            label="Planning model"
            value={pickerConfig.plan_model}
            onchange={(event) => select({ plan_model: event.currentTarget.value })}
            options={pickerConfig.native_models.map((model) => ({ value: model, label: model }))}
          />
        {/if}

        {#if pickerConfig.small_model != null && pickerConfig.native_models.length > 1}
          <SelectField
            label="Background model"
            value={pickerConfig.small_model}
            onchange={(event) => select({ small_model: event.currentTarget.value })}
            options={pickerConfig.native_models.map((model) => ({ value: model, label: model }))}
          />
        {/if}
      </div>
    </div>
  {/if}

  {#if configuration.isError}
    <Callout tone="danger" title="Route published. Client setup could not be generated.">
      {errorMessage(configuration.error)}
      {#snippet actions()}
        <Button small onclick={() => configuration.refetch()}>Retry</Button>
        {#if chosen || preferredClient}<Button
            variant="quiet"
            small
            onclick={() => choose({ platform: defaultPlatform })}
          >
            Use route defaults
          </Button>{/if}
      {/snippet}
    </Callout>
  {:else if !config}
    <Skeleton label="Generating client setup…" rows={4} />
  {:else}
    <div class="meta-bar">
      <span>{config.adapters.map(adapterLabel).join(', ')}{config.paid_models?.length ? ' · Paid API' : ''}</span>
      <code class="base-url">{config.base_url}</code>
    </div>

    <p class="key-note">
      Set <code>OLP_API_KEY</code> to an <a href={resolve('keys')}>authorized project key</a>. Keep your subscription
      token private.
    </p>

    {#if codexCliCommand}
      <div class="code-panel">
        <div class="code-header">
          <span>Quick apply with OLP CLI</span>
          <CopyButton value={codexCliCommand} label="Copy command" copiedLabel="Copied" />
        </div>
        <CodeBlock label="Quick apply with OLP CLI" maxHeight="24rem" code={codexCliCommand} />
      </div>
    {/if}

    {#snippet manual()}
      {@const manualLabel = config.file
        ? `${config.file} (${config.format.toUpperCase()})`
        : `Shell environment (${config.format.toUpperCase()})`}
      <div class="code-panel">
        <div class="code-header">
          <span>{manualLabel}</span>
          <CopyButton value={config.configuration} label="Copy" copiedLabel="Copied" />
        </div>
        <CodeBlock label={manualLabel} maxHeight="24rem" code={config.configuration} />
      </div>
    {/snippet}
    {#if config.instructions}
      <div class="pre-wrap">{config.instructions}</div>
    {/if}
    {#if codexCliCommand}
      <Advanced label="Manual configuration">{@render manual()}</Advanced>
    {:else}
      {@render manual()}
    {/if}

    {#each config.additional_files ?? [] as file (file.file)}
      {@const fileLabel = `${file.file} (${file.format.toUpperCase()})`}
      <div class="code-panel">
        <div class="code-header">
          <span>{fileLabel}</span>
          <CopyButton value={file.configuration} label={`Copy ${file.file}`} copiedLabel="Copied" />
        </div>
        <CodeBlock label={fileLabel} maxHeight="24rem" code={file.configuration} />
      </div>
    {/each}

    {#if config.qualification_gaps.length}
      <Advanced label="Compatibility & qualification notes">
        <ul class="notes-list">
          {#each config.qualification_gaps as gap (gap)}
            <li>{gap}</li>
          {/each}
        </ul>
      </Advanced>
    {/if}
  {/if}

  {#if onGatewayURLChange}
    <Advanced label="Gateway address" open={configuration.isError}>
      <InputField
        label="Public gateway URL"
        hint="Override if clients use a different origin."
        type="url"
        value={gatewayURL}
        onchange={(event) => onGatewayURLChange(event.currentTarget.value)}
      />
    </Advanced>
  {/if}
</section>

<style>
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
    color: var(--foreground-muted);
    overflow-wrap: anywhere;
  }

  .pre-wrap {
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    font-size: var(--text-body-sm);
  }

  .base-url {
    font-size: var(--text-caption);
    color: var(--foreground-muted);
  }

  .key-note {
    font-size: var(--text-body-sm);
    color: var(--foreground-muted);
  }

  .code-panel {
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
    border-radius: var(--radius-card) var(--radius-card) 0 0;
    background: var(--surface);
    font-size: var(--text-caption);
    font-weight: 500;
  }

  .code-panel :global(.code-block) {
    margin: 0;
    padding: 0.875rem;
    border: 0;
    border-radius: 0 0 var(--radius-card) var(--radius-card);
    line-height: 1.5;
    white-space: pre;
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
