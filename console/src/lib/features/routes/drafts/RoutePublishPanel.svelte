<script lang="ts">
  import { playgroundTemplates } from '#lib/requestTemplates.js';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { stateTitle } from '#lib/format.js';
  import RoutingPreferencesForm from '#lib/features/routes/routing/RoutingPreferencesForm.svelte';
  import { resolve } from '$app/paths';
  import { modesFor } from './routeOperations.js';
  import type { RouteDraftEditorState } from './routeDraftEditor.svelte.js';
  let { editor }: { editor: RouteDraftEditorState } = $props();
  const examples = $derived(
    playgroundTemplates.filter(
      (example) =>
        example.operation === editor.simulationOperation &&
        (editor.simulationDialect
          ? (example.inspectDialect ?? example.nativeDialect) === editor.simulationDialect
          : (example.surface ?? 'openai') === editor.simulationSurface)
    )
  );
</script>

<aside class="card publish-panel" aria-labelledby="publish-heading">
  <h2 id="publish-heading">Preview and activate</h2>
  <p>Changes are saved automatically before validation, simulation or activation.</p>
  {#if editor.isNew}
    <Button
      variant="primary"
      disabled={!editor.canManage || editor.publicationBlocked}
      onclick={() => editor.create(true)}
    >
      Save &amp; Activate
    </Button>
  {:else if editor.draft.data}
    {@const draft = editor.draft.data}
    <div class="form-actions">
      <Button
        busy={editor.busy === 'validate'}
        disabled={!editor.canManage || editor.publicationBlocked}
        onclick={() => editor.validate(draft)}
      >
        {editor.busy === 'validate' ? 'Validating…' : 'Validate draft'}
      </Button>
      <Button
        variant="primary"
        busy={editor.busy === 'activate'}
        disabled={!editor.canManage || editor.publicationBlocked}
        onclick={() => editor.activate(draft)}
      >
        {editor.busy === 'activate' ? 'Activating…' : editor.hasUnsavedChanges ? 'Save & Activate' : 'Activate route'}
      </Button>
    </div>
    {#if editor.activation}
      <Callout tone="success" title={`Revision ${editor.activation.revision} active`}>
        Runtime generation {editor.activation.runtime_generation.sequence}
        {#snippet actions()}
          <a
            class="button button-secondary button-sm"
            href={resolve(`routes/${editor.activation?.route_id ?? ''}/revisions`)}
          >
            View revision history
          </a>
        {/snippet}
      </Callout>
    {/if}
    <hr />
    <SelectField
      label="Dry-run operation"
      bind:value={editor.simulationOperation}
      options={editor.operations.map((operation) => ({ value: operation, label: stateTitle(operation) }))}
    />
    <SelectField
      label="Client surface"
      bind:value={editor.simulationSurface}
      options={editor.surfaces.map((surface) => ({ value: surface, label: surface }))}
    />
    <SelectField
      label="Transport mode"
      bind:value={editor.simulationMode}
      options={modesFor(editor.simulationOperation).map((mode) => ({ value: mode, label: stateTitle(mode) }))}
    />

    <RoutingPreferencesForm
      bind:value={editor.routingPreferences}
      id="simulation-routing"
      disabled={Boolean(editor.busy)}
    />
    <InputField
      label="Dry-run seed"
      bind:value={editor.seed}
      onkeydown={(event) => {
        // Enter would implicitly submit the studio form and re-save the draft.
        if (event.key !== 'Enter' || event.isComposing) return;
        event.preventDefault();
        if (editor.canManage && !editor.publicationBlocked && !editor.busy) void editor.simulate(draft);
      }}
    />
    <SelectField
      label="Native request dialect"
      bind:value={editor.simulationDialect}
      placeholder="Default for operation and surface"
      options={editor.inspectionDialects.map((dialect) => ({ value: dialect, label: dialect }))}
    />
    {#if examples.length}
      <div class="form-field">
        <label for="simulation-example">Request example</label>
        <select
          id="simulation-example"
          value=""
          onchange={(event) => {
            const example = examples.find((item) => item.key === event.currentTarget.value);
            if (example) {
              editor.simulationSurface = example.nativeDialect ? 'native' : (example.surface ?? 'openai');
              editor.simulationDialect = example.inspectDialect ?? example.nativeDialect ?? '';

              editor.simulationRequestJson = JSON.stringify(
                {
                  ...example.request,
                  ...('model' in example.request ? { model: editor.slug } : {}),
                  ...(example.operation === 'generation' && ['openai', 'anthropic'].includes(editor.simulationSurface)
                    ? { stream: editor.simulationMode === 'streaming' }
                    : {})
                },
                null,
                2
              );
            }
            event.currentTarget.value = '';
          }}
        >
          <option value="">Choose an example</option>
          {#each examples as example (example.key)}<option value={example.key}>
              {example.label}
            </option>{/each}
        </select>
      </div>
    {/if}
    <TextareaField
      label="Native request for inspection"
      hint="Leave empty to check target eligibility only, or paste a native request naming this route to inspect the prepared plan and check each target's context window against its token count. Simulation sends the request to the management server and redacts request content from the result. It runs no inference, jobs or tools."
      class="mono"
      bind:value={editor.simulationRequestJson}
      rows={7}
      spellcheck="false"
      placeholder={`{"model":"${editor.slug}","messages":[{"role":"user","content":"Example"}]}`}
    />
    <div class="form-actions">
      <Button
        busy={editor.busy === 'simulate'}
        disabled={!editor.canManage || editor.publicationBlocked}
        onclick={() => editor.simulate(draft)}
      >
        {editor.busy === 'simulate' ? 'Simulating…' : 'Simulate order'}
      </Button>
      <a class="table-link" href="#route-fixtures"> Check saved request fixtures </a>
    </div>
  {/if}
</aside>

<style>
  .publish-panel {
    position: sticky;
    top: 5rem;
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--space);
    max-height: calc(100dvh - 10rem);
    overflow-y: auto;
    padding: var(--pad-card);
  }
  .publish-panel > p {
    color: var(--foreground-muted);
  }
  hr {
    width: 100%;
    margin: 0;
    border-top: 1px solid var(--border-hairline);
  }

  @media (max-width: 64rem) {
    .publish-panel {
      position: static;
      max-height: none;
      overflow: visible;
    }
  }
</style>
