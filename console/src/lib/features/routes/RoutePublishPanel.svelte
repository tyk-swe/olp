<script lang="ts">
  import { playgroundTemplates } from '#lib/requestTemplates.js';
  import Callout from '#lib/components/Callout.svelte';
  import { stateTitle } from '#lib/format.js';
  import RoutingPreferencesForm from './RoutingPreferencesForm.svelte';
  import { resolve } from '$app/paths';
  import { modesFor } from '#lib/features/routes/routeOperations.js';
  import type { RouteDraftEditorState } from '#lib/features/routes/routeDraftEditor.svelte.js';
  let { editor }: { editor: RouteDraftEditorState } = $props();
  const examples = $derived(
    playgroundTemplates.filter(
      (example) =>
        example.operation === editor.simulationOperation &&
        (editor.simulationDialect
          ? (example.inspectDialect ?? example.nativeDialect) ===
            editor.simulationDialect
          : (example.surface ?? 'openai') === editor.simulationSurface)
    )
  );
</script>

<aside class="card publish-panel" aria-labelledby="publish-heading">
  <h2 id="publish-heading">Test before activation</h2>
  <p>
    Save before you simulate or validate. Saving clears earlier validation, and
    activation validates the saved draft.
  </p>
  {#if editor.policyDirty}<p role="status">
      Save or reload the routing policy before previewing or activating this
      route.
    </p>{/if}

  {#if !editor.isNew && editor.draft.data}
    {@const draft = editor.draft.data}
    <div class="form-actions">
      <button
        class="button button-secondary"
        type="button"
        onclick={() => editor.validate(draft)}
        disabled={!editor.canManage || editor.publicationBlocked}
        aria-busy={editor.busy === 'validate' || undefined}
      >
        {editor.busy === 'validate' ? 'Validating…' : 'Validate draft'}
      </button>
      <button
        class="button button-primary"
        type="button"
        onclick={() => editor.activate(draft)}
        disabled={!editor.canManage || editor.publicationBlocked}
        aria-busy={editor.busy === 'activate' || undefined}
      >
        {editor.busy === 'activate' ? 'Activating…' : 'Activate route'}
      </button>
    </div>
    {#if editor.activation}
      <Callout
        tone="success"
        title={`Revision ${editor.activation.revision} active`}
      >
        Runtime generation {editor.activation.runtime_generation.sequence}
        {#snippet actions()}
          <a
            class="button button-secondary button-sm"
            href={resolve(
              `routes/${editor.activation?.route_id ?? ''}/revisions`
            )}
          >
            View revision history
          </a>
        {/snippet}
      </Callout>
    {/if}
    <hr />
    <div class="form-field">
      <label for="simulation-operation">Dry-run operation</label>
      <select id="simulation-operation" bind:value={editor.simulationOperation}>
        {#each editor.operations as operation (operation)}
          <option value={operation}>{stateTitle(operation)}</option>
        {/each}
      </select>
    </div>
    <div class="form-field">
      <label for="simulation-surface">Client surface</label>
      <select id="simulation-surface" bind:value={editor.simulationSurface}>
        {#each editor.surfaces as surface (surface)}
          <option value={surface}>{surface}</option>
        {/each}
      </select>
    </div>
    <div class="form-field">
      <label for="simulation-mode">Transport mode</label>
      <select id="simulation-mode" bind:value={editor.simulationMode}>
        {#each modesFor(editor.simulationOperation) as mode (mode)}
          <option value={mode}>{stateTitle(mode)}</option>
        {/each}
      </select>
    </div>

    <RoutingPreferencesForm
      bind:value={editor.routingPreferences}
      id="simulation-routing"
      disabled={Boolean(editor.busy)}
    />
    <div class="form-field">
      <label for="simulation-seed">Dry-run seed</label>
      <input
        id="simulation-seed"
        bind:value={editor.seed}
        onkeydown={(event) => {
          // Enter would implicitly submit the studio form and re-save the draft.
          if (event.key !== 'Enter' || event.isComposing) return;
          event.preventDefault();
          if (editor.canManage && !editor.publicationBlocked && !editor.busy)
            void editor.simulate(draft);
        }}
      />
    </div>
    <div class="form-field">
      <label for="simulation-dialect">Native request dialect</label>
      <select id="simulation-dialect" bind:value={editor.simulationDialect}>
        <option value="">Default for operation and surface</option>
        {#each editor.inspectionDialects as dialect (dialect)}
          <option value={dialect}>{dialect}</option>
        {/each}
      </select>
    </div>
    {#if examples.length}
      <div class="form-field">
        <label for="simulation-example">Request example</label>
        <select
          id="simulation-example"
          value=""
          onchange={(event) => {
            const example = examples.find(
              (item) => item.key === event.currentTarget.value
            );
            if (example) {
              editor.simulationSurface = example.nativeDialect
                ? 'native'
                : (example.surface ?? 'openai');
              editor.simulationDialect =
                example.inspectDialect ?? example.nativeDialect ?? '';

              editor.simulationRequestJson = JSON.stringify(
                {
                  ...example.request,
                  ...('model' in example.request ? { model: editor.slug } : {}),
                  ...(example.operation === 'generation' &&
                  ['openai', 'anthropic'].includes(editor.simulationSurface)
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
    <div class="form-field">
      <label for="simulation-request">Native request for inspection</label>
      <textarea
        id="simulation-request"
        class="mono"
        bind:value={editor.simulationRequestJson}
        rows="7"
        spellcheck="false"
        placeholder={`{"model":"${editor.slug}","messages":[{"role":"user","content":"Example"}]}`}
        aria-describedby="simulation-request-help"></textarea>
      <small id="simulation-request-help">
        Leave empty to check target eligibility only, or paste a native request
        naming this route to inspect the prepared plan and check each target's
        context window against its token count. Simulation sends the request to
        the management server and redacts request content from the result. It
        runs no inference, jobs or tools.
      </small>
    </div>
    <div class="form-actions">
      <button
        class="button button-secondary"
        type="button"
        onclick={() => editor.simulate(draft)}
        disabled={!editor.canManage || editor.publicationBlocked}
        aria-busy={editor.busy === 'simulate' || undefined}
      >
        {editor.busy === 'simulate' ? 'Simulating…' : 'Simulate order'}
      </button>
      <a class="table-link" href="#route-fixtures">
        Check saved request fixtures
      </a>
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
