<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import { untrack } from 'svelte';
  import { copyText } from '#lib/clipboard.js';
  import Callout from '#lib/components/Callout.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import { errorMessage } from '#lib/management/http.js';
  import {
    getCodeClientConfiguration,
    type CodeClient,
    type CodeClientPlatform,
    type CodeClientConfiguration,
    type CodeClientSelection,
    type CodeRoute
  } from '#lib/features/code-mode/api.js';
  import { codeKeys } from './codeKeys';
  import { adapterLabel, clientLabel } from './presentation';

  let {
    route,
    gatewayURL
  }: {
    route: CodeRoute;
    gatewayURL: string;
  } = $props();
  let copied = $state('');

  const platformLabels: Record<CodeClientPlatform, string> = {
    linux: 'Linux',
    macos: 'macOS',
    windows: 'Windows (PowerShell)'
  };
  const platforms = Object.entries(platformLabels).map(([value, label]) => ({
    value,
    label
  }));

  let chosen = $state<{ revisionId: string; selection: CodeClientSelection }>();
  const selection = $derived<CodeClientSelection>(
    chosen?.revisionId === route.revision_id ? chosen.selection : {}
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
    configuration: `code-client-configuration-${route.id}`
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

  function choose(selection: CodeClientSelection) {
    copied = '';
    chosen = { revisionId: route.revision_id, selection };
  }

  function select(change: CodeClientSelection) {
    choose({ ...selection, ...change });
  }

  function selectClient(client: CodeClient) {
    choose({ client, platform: selection.platform ?? pickerConfig?.platform });
  }
</script>

<section class="card" aria-label="Client configuration">
  <h3>Client configuration</h3>
  {#if pickerConfig}
    <div class="selection" aria-busy={configuration.isFetching}>
      <SegmentedRadioGroup
        label="Platform"
        name={ids.platform}
        value={pickerConfig.platform}
        items={platforms}
        onChange={(platform) =>
          select({ platform: platform as CodeClientPlatform })}
      />
      {#if pickerConfig.supported_clients.length > 1}
        <SegmentedRadioGroup
          label="Client"
          name={ids.client}
          value={pickerConfig.client}
          items={pickerConfig.supported_clients.map((client) => ({
            value: client,
            label: clientLabel(client)
          }))}
          onChange={(client) => selectClient(client as CodeClient)}
        />
      {/if}
      <div class="form-field">
        <label for={ids.model}>Client model</label>
        <select
          id={ids.model}
          value={pickerConfig.model}
          onchange={(event) => select({ model: event.currentTarget.value })}
        >
          {#each pickerConfig.native_models as model (model)}<option
              value={model}
            >
              {model}
            </option>{/each}
        </select>
      </div>
      {#if pickerConfig.plan_model != null}
        <div class="form-field">
          <label for={ids.planModel}>Planning model</label>
          <select
            id={ids.planModel}
            aria-describedby="{ids.planModel}-help"
            value={pickerConfig.plan_model}
            onchange={(event) =>
              select({ plan_model: event.currentTarget.value })}
          >
            {#each pickerConfig.native_models as model (model)}<option
                value={model}
              >
                {model}
              </option>{/each}
          </select>
          <small id="{ids.planModel}-help">
            {pickerConfig.client === 'claude-code'
              ? 'Plan mode, through opusplan; other requests use the selected model.'
              : 'The plan agent; the build agent uses the selected model.'}
          </small>
        </div>
      {/if}
      {#if pickerConfig.small_model != null}
        <div class="form-field">
          <label for={ids.smallModel}>Background model</label>
          <select
            id={ids.smallModel}
            aria-describedby="{ids.smallModel}-help"
            value={pickerConfig.small_model}
            onchange={(event) =>
              select({ small_model: event.currentTarget.value })}
          >
            {#each pickerConfig.native_models as model (model)}<option
                value={model}
              >
                {model}
              </option>{/each}
          </select>
          <small id="{ids.smallModel}-help">
            {pickerConfig.client === 'claude-code'
              ? 'Haiku-class and other background requests.'
              : 'Session titles and other small tasks.'}
          </small>
        </div>
      {/if}
    </div>
  {/if}
  {#if configuration.isError}<Callout tone="danger">
      {errorMessage(configuration.error)}
      {#snippet actions()}
        <button
          class="button button-secondary"
          type="button"
          onclick={() => configuration.refetch()}
        >
          Retry
        </button>
        {#if Object.keys(selection).length}<button
            type="button"
            class="button button-secondary"
            onclick={() => (chosen = undefined)}
          >
            Use defaults
          </button>{/if}
      {/snippet}
    </Callout>
  {:else if !config}<p role="status">Loading supported configuration…</p>
  {:else}
    <dl>
      <dt>{config.adapters.length > 1 ? 'Subscriptions' : 'Subscription'}</dt>
      <dd class="badges">
        {#each config.adapters as adapter (adapter)}
          <span class="badge">{adapterLabel(adapter)}</span>
        {/each}
      </dd>
      <dt>Client channel</dt>
      <dd>
        {clientLabel(config.client)}
        {config.client_version || 'Unqualified'}
      </dd>
      <dt>Route base URL</dt>
      <dd><code>{config.base_url}</code></dd>
      <dt>Published models</dt>
      <dd>{config.native_models.join(', ')}</dd>
    </dl>
    <p>
      Use your authorized OLP key. No upstream subscription credential belongs
      on the client machine.
    </p>
    <p>
      Merge generated entries into your existing files, preserving other tools
      and settings. Choose which tools to use in your client.
    </p>
    <p>{config.instructions}</p>
    {#if config.qualification_gaps.length}<h4>Qualification gaps</h4>
      <ul>
        {#each config.qualification_gaps as gap (gap)}<li>{gap}</li>{/each}
      </ul>{/if}
    <div class="form-field">
      <label for={ids.configuration}>
        Generated configuration · {config.format.toUpperCase()}
      </label>
      <textarea
        id={ids.configuration}
        aria-describedby="{ids.configuration}-help"
        readonly
        value={config.configuration}
        rows="12"></textarea>
      <small id="{ids.configuration}-help">
        {config.file
          ? `Destination: ${config.file}. Follow the merge instructions above.`
          : 'Source this file in your shell before starting the client.'}
      </small>
    </div>
    <button
      class="button button-secondary"
      type="button"
      onclick={async () =>
        (copied = (await copyText(config.configuration))
          ? 'Configuration copied.'
          : 'Clipboard unavailable; select and copy the configuration.')}
    >
      Copy configuration
    </button>
    {#each config.additional_files ?? [] as file, index (file.file)}
      <div class="form-field">
        <label for="{ids.configuration}-additional-{index}">
          {file.file} · {file.format.toUpperCase()}
        </label>
        <textarea
          id="{ids.configuration}-additional-{index}"
          readonly
          value={file.configuration}
          rows="10"></textarea>
        <small>
          Merge these entries into {file.file}. Keep OLP_API_KEY in your
          environment.
        </small>
      </div>
      <button
        class="button button-secondary"
        type="button"
        onclick={async () =>
          (copied = (await copyText(file.configuration))
            ? `${file.file} copied.`
            : 'Clipboard unavailable; select and copy the configuration.')}
      >
        Copy {file.file}
      </button>
    {/each}
    <p role="status">{copied}</p>
  {/if}
</section>

<style>
  section {
    padding: 1.25rem;
    display: grid;
    gap: 0.75rem;
  }
  h3,
  h4,
  dt {
    font-weight: 600;
  }
  .selection {
    display: grid;
    gap: 0.75rem;
  }
  dl {
    display: grid;
    gap: 0.4rem;
  }
  dd,
  p,
  li,
  small {
    color: var(--foreground-subtle);
    overflow-wrap: anywhere;
    line-height: 1.6;
  }
  .badges {
    display: flex;
    flex-wrap: wrap;
    gap: 0.4rem;
  }
  ul {
    list-style: disc;
    padding-left: 1.25rem;
  }
  textarea {
    overflow: auto;
    max-height: 30rem;
    background: var(--code-bg);
    padding: 1rem;
  }
</style>
