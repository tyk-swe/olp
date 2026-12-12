<script lang="ts">
  import RoutingPreferencesForm from '#lib/features/routes/routing/RoutingPreferencesForm.svelte';
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import PlaygroundDryRun from './PlaygroundDryRun.svelte';
  import { publicNativeOperations } from './nativeOperation';
  import { playgroundTemplates } from '#lib/requestTemplates.js';
  import { errorMessage } from '#lib/management/http.js';
  import { isApplePlatform } from '#lib/platform.js';
  import type { PlaygroundState } from './playgroundState.svelte';

  let { playground }: { playground: PlaygroundState } = $props();

  const surfaceLocked = $derived(
    playground.composer === 'advanced' &&
      playground.operation !== 'generation' &&
      playground.operation !== 'token_count'
  );
  const inspectionSurface = $derived(playground.plan.inspection.surface);
  const clientSurface = $derived(
    publicNativeOperations.has(playground.activeOperation) ? inspectionSurface : playground.surface
  );
  const operations = [
    { value: 'generation', label: 'Generation' },
    { value: 'decision', label: 'Decisions' },
    { value: 'ocr', label: 'OCR' },
    { value: 'search', label: 'Web search' },
    { value: 'token_count', label: 'Token count' },
    { value: 'embeddings', label: 'Embeddings' },
    { value: 'moderation', label: 'Moderation' },
    { value: 'rerank', label: 'Rerank' },
    { value: 'classification', label: 'Classification' },
    { value: 'scoring', label: 'Scoring' },
    { value: 'translation', label: 'Audio translation' },
    { value: 'realtime', label: 'Realtime event trace' }
  ];
  const surfaceLabels: Partial<Record<PlaygroundState['plan']['inspection']['surface'], string>> = {
    openai: 'OpenAI',
    anthropic: 'Anthropic',
    gemini: 'Gemini'
  };
  const composerModes = [
    { value: 'basic', label: 'Basic' },
    { value: 'advanced', label: 'Advanced' }
  ];
  const modes = [
    { value: 'text', label: 'Text' },
    { value: 'tools', label: 'Tools' },
    { value: 'structured', label: 'Structured output' }
  ];
  const isMac = isApplePlatform();

  const running = $derived(playground.mutation.isPending || playground.streaming);

  function submitShortcut(event: KeyboardEvent) {
    if (event.key !== 'Enter' || !(event.metaKey || event.ctrlKey)) return;
    event.preventDefault();
    if (running || Boolean(playground.plan.submissionError)) return;
    (event.currentTarget as HTMLTextAreaElement).form?.requestSubmit();
  }
</script>

<form class="card composer stack" onsubmit={playground.submit}>
  <SegmentedRadioGroup
    label="Composer"
    name="playground-composer"
    value={playground.composer}
    items={composerModes}
    onChange={(value) => {
      if (value === 'basic' || value === 'advanced') playground.composer = value;
    }}
  />
  {#if playground.composer === 'advanced'}
    <div class="route-grid">
      <div class="form-field">
        <label for="playground-operation">Operation</label><select
          id="playground-operation"
          bind:value={playground.operation}
        >
          {#each operations as option (option.value)}<option value={option.value}>
              {option.label}
            </option>{/each}
        </select>
        {#if !playground.operationKnown}<small class="field-error" role="alert">
            The selected route does not offer this operation.
          </small>{:else if playground.routeOperations == null}<small class="policy-note" role="status">
            Route capabilities are unknown until you enter an active route. The route makes the final decision.
          </small>{/if}
      </div>
      {#if playground.operation === 'realtime'}
        <p class="policy-note">
          The local trace viewer below does not use a route or request template and starts no session.
        </p>
      {:else}
        <SelectField
          label="Template"
          value={playground.templateKey}
          hint="Loads a request document; tools are never executed."
          options={playgroundTemplates.map((template) => ({ value: template.key, label: template.label }))}
          onchange={(event) => playground.applyTemplate(event.currentTarget.value)}
        />
      {/if}
    </div>
  {:else}
    <SegmentedRadioGroup
      label="Test mode"
      name="playground-mode"
      value={playground.mode}
      items={modes}
      onChange={(value) => {
        if (value === 'text' || value === 'tools' || value === 'structured') playground.mode = value;
      }}
    />
  {/if}
  <div class="route-grid">
    <div class="form-field">
      <label for="playground-model">Route slug</label><input
        id="playground-model"
        bind:value={playground.model}
        list="playground-routes"
        autocomplete="off"
        placeholder="support-chat"
        aria-describedby="model-help route-status"
      />
      <datalist id="playground-routes">
        {#each playground.routes.data ?? [] as route (route.id)}
          <option value={route.slug}></option>
        {/each}
      </datalist>
      <small id="model-help"> Choose an active route suggestion or enter its public slug. </small>
      <div id="route-status">
        <QueryView
          query={playground.routes}
          loading="Loading active routes…"
          failure={`${errorMessage(playground.routes.error, 'Active routes could not be loaded.')} You can still enter a route slug.`}
          retryLabel="Retry routes"
          compact
        >
          {#if playground.routes.data?.length === 0}
            <small> No active routes are available. Activate a route to get started. </small>
          {/if}
        </QueryView>
      </div>
    </div>
    <SelectField
      label="Client surface"
      bind:value={
        () => clientSurface,
        (surface: PlaygroundState['plan']['inspection']['surface']) => {
          if (surface !== 'native' && surface !== 'bedrock') playground.surface = surface;
        }
      }
      disabled={surfaceLocked}
      hint={surfaceLocked ? undefined : 'Capability filtering uses this originating protocol.'}
      options={Object.entries(surfaceLabels).map(([value, label]) => ({ value, label }))}
    >
      {#if clientSurface === 'native'}<option value="native">Native</option>{/if}
    </SelectField>
  </div>
  {#if playground.composer === 'basic'}
    <div class="route-grid">
      <InputField
        label="Temperature"
        bind:value={playground.temperature}
        inputmode="decimal"
        autocomplete="off"
        placeholder="Provider default"
        hint="0 through 2."
      />
      <InputField
        label="Max output tokens"
        bind:value={playground.maxOutputTokens}
        inputmode="numeric"
        autocomplete="off"
        placeholder="Provider default"
        hint="1 through 1048576."
      />
    </div>
    <TextareaField
      label="Prompt"
      bind:value={playground.input}
      rows={9}
      onkeydown={submitShortcut}
      placeholder="Ask the model something…"
    />
    {#if playground.mode === 'tools'}<TextareaField
        label="Tools JSON"
        bind:value={playground.toolsJson}
        rows={12}
        class="mono"
        onkeydown={submitShortcut}
        spellcheck="false"
      />{/if}
    {#if playground.mode === 'structured'}<TextareaField
        label="JSON Schema"
        bind:value={playground.schemaJson}
        rows={12}
        class="mono"
        onkeydown={submitShortcut}
        spellcheck="false"
      />{/if}
  {:else if playground.operation !== 'realtime' && playground.operation !== 'translation'}
    <TextareaField
      label="Request JSON"
      bind:value={playground.rawJson}
      rows={16}
      class="mono"
      onkeydown={submitShortcut}
      spellcheck="false"
      hint="Raw public request body. The route slug above replaces its model field, and provider addresses cannot be set here."
    />
  {/if}
  {#if playground.activeOperation === 'generation'}
    <div class="form-field">
      <CheckField
        label="Stream the response"
        bind:checked={() => playground.streamEnabled, (checked) => playground.toggleStream(checked)}
        disabled={playground.streaming}
      />
      {#if playground.streamEnabled && playground.streamCheck === 'checking'}<small class="inline-status" role="status">
          Checking streaming eligibility…
        </small>{:else if playground.streamEnabled && playground.streamCheckMessage}<small
          class="policy-note"
          role="status"
        >
          {playground.streamCheckMessage}
        </small>{/if}
    </div>
  {/if}
  {#if playground.validationError}<p class="field-error" role="alert">
      {playground.validationError}
    </p>{/if}
  {#if playground.strictSelected && playground.activeOperation !== 'realtime'}<p class="policy-note" role="status">
      This route requires a client that retains its native observation and continuation contract. Use the public strict
      client below with an authorized inference key.
    </p>{/if}
  <RoutingPreferencesForm bind:value={playground.routing} id="playground-routing" disabled={running} />
  <PlaygroundDryRun {playground} />

  <FormActions
    sticky
    submit="Run test"
    busyLabel="Running…"
    busy={running}
    disabled={Boolean(playground.plan.submissionError)}
  >
    {#if playground.streaming}<Button onclick={playground.cancelStream}>Cancel</Button>{/if}
    {#if playground.streamText || playground.streamDone || playground.streamProblem || playground.mutation.data}
      <Button onclick={playground.clearResult}>Clear</Button>
    {/if}
    <span class="shortcut-hint" aria-hidden="true">
      <kbd>{isMac ? '⌘' : 'Ctrl'}</kbd><kbd>↵</kbd>
    </span>
  </FormActions>
</form>

<style>
  .composer {
    min-width: 0;
    padding: var(--pad-card);
  }
  .route-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: var(--space);
    align-items: start;
  }
  .shortcut-hint {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    margin-left: auto;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .shortcut-hint kbd {
    padding: 0.05rem 0.4rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-item);
    font-family: var(--font-mono);
  }
  .policy-note {
    color: var(--warning);
  }
  @media (max-width: 40rem) {
    .route-grid {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  @media (hover: none) {
    .shortcut-hint {
      display: none;
    }
  }
</style>
