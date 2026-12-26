<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { stateTitle } from '#lib/format.js';
  import { selectActiveRoutes, routeQueries } from '#lib/domain/routes/api.js';
  import type { components } from '#lib/management/schema.js';
  import { getGuardrailPreview, type PreviewEntry, type PreviewSelection } from './api';
  import { combinedQuery } from './combinedQuery';
  import { scopeLabels } from './scopeLabels';
  import { guardrailKeys } from '#lib/domain/guardrails/api.js';
  import { apiKeyQueries } from '#lib/domain/api-keys/api.js';

  const generation = [
    ['openai-chat', 'OpenAI Chat Completions'],
    ['openai-responses', 'OpenAI Responses'],
    ['openai-completions', 'OpenAI Completions'],
    ['anthropic-messages', 'Anthropic Messages'],
    ['gemini-generate-content', 'Gemini Generate Content'],
    ['gemini-interactions', 'Gemini Interactions'],
    ['bedrock-converse', 'Bedrock Converse'],
    ['mistral-fim', 'Mistral Fill-in-the-Middle'],
    ['cohere-chat-v2', 'Cohere Chat']
  ] as const;
  const batchSurfaces = [
    ['openai-batch', 'OpenAI Batch'],
    ['anthropic-batch', 'Anthropic Batch'],
    ['gemini-batch', 'Gemini Batch'],
    ['cloud-batch', 'Cloud Batch']
  ] as const;
  const uninspected: Readonly<Record<string, readonly string[]>> = {
    bedrock_invoke: ['bedrock-invoke'],
    realtime: ['openai-realtime', 'gemini-live', 'native-duplex'],
    passthrough: ['native']
  };
  const transformed: readonly string[] = [
    'openai-embeddings',
    'openai-moderation',
    'rerank',
    'openai-input-tokens',
    'anthropic-count-tokens',
    'gemini-count-tokens'
  ] satisfies components['schemas']['SimulationDialect'][];
  const deliveryLabels: Record<NonNullable<PreviewSelection['mode']>, string> = {
    unary: 'Buffered',
    streaming: 'Streaming'
  };
  const partialNotice = 'This preview shows only guardrails you can view. Full-policy compatibility is not shown.';
  const notes: Record<PreviewEntry['notes'][number], string> = {
    rewrite_unavailable: 'This surface cannot apply the configured rewrite.',
    retained_output_uninspected: 'This guardrail is incompatible with provider-retained output.',
    streaming_unavailable: 'This guardrail cannot inspect the selected stream.',
    surface_uninspected: 'This surface cannot run this guardrail.'
  };

  const routes = createQuery(routeQueries.all);
  const keys = createQuery(apiKeyQueries.all);
  const dialects = createQuery(routeQueries.dialects);
  let routeId = $state('');
  let keyId = $state('');
  let operation = $state('');
  let surface = $state('');
  let delivery = $state<PreviewSelection['mode']>('unary');
  let retainsOutput = $state(false);
  let submitted = $state<PreviewSelection | null>(null);

  const activeRoutes = $derived(selectActiveRoutes(routes.data ?? []));
  const selectedRoute = $derived(activeRoutes.find((item) => item.id === routeId));
  const availableKeys = $derived(
    selectedRoute ? (keys.data ?? []).filter((key) => (key.project_id ?? null) === selectedRoute.project_id) : []
  );
  const operationDialects = $derived(
    (dialects.data?.items ?? []).filter(
      (item) =>
        item.operation === operation &&
        (selectedRoute?.latest_revision.fidelity.mode === 'strict' ||
          ['decision', 'ocr', 'search'].includes(operation) ||
          transformed.includes(item.id))
    )
  );
  const surfaces = $derived(
    operation === 'generation'
      ? generation.map(([id, label]) => ({ id, label }))
      : operation === 'batch'
        ? batchSurfaces.map(([id, label]) => ({ id, label }))
        : [
            ...operationDialects.map(({ id, label }) => ({ id, label })),
            ...(uninspected[operation] ?? []).map((id) => ({ id, label: id })),
            ...(!uninspected[operation] && operation && !operationDialects.length
              ? [{ id: 'openai', label: 'OpenAI' }]
              : [])
          ]
  );
  const canStream = $derived(
    ['generation', 'bedrock_invoke', 'image_generation', 'image_edit', 'speech', 'transcription'].includes(operation)
  );
  const preview = createQuery(() => ({
    queryKey: guardrailKeys.preview(submitted),
    queryFn: ({ queryKey: [, , input], signal }) => (input ? getGuardrailPreview(input, signal) : null),
    enabled: submitted !== null,
    retry: false,
    gcTime: 0,
    refetchOnWindowFocus: false
  }));

  function clearRouteSelection() {
    keyId = '';
    operation = '';
    clearSurfaceSelection();
  }

  function clearSurfaceSelection() {
    surface = '';
    delivery = 'unary';
    retainsOutput = false;
  }

  function inspect(event: SubmitEvent) {
    event.preventDefault();
    if (submitted) {
      void preview.refetch();
      return;
    }
    submitted = {
      route_id: routeId,
      api_key_id: keyId,
      operation,
      surface,
      mode: canStream ? delivery : 'unary',
      retains_output: surface === 'openai-responses' && retainsOutput
    };
  }

  const inputs = $derived(combinedQuery([routes, keys, dialects]));
  const previewRows = $derived(preview.data?.entries.map((entry, index) => ({ entry, index })));
</script>

<section class="section" aria-labelledby="preview-heading">
  <h2 id="preview-heading">Preview guardrails before dispatch</h2>
  <QueryView
    query={inputs}
    loading="Loading routes, keys and surfaces…"
    emptyWhen={!activeRoutes.length}
    keepOnRefreshError
  >
    {#snippet empty()}
      <EmptyState title="No active routes">
        Publish an active route first to preview which guardrail policies apply at dispatch time.
      </EmptyState>
    {/snippet}
    <form
      class="card form-card"
      onsubmit={inspect}
      oninput={() => {
        submitted = null;
      }}
    >
      <FormRequiredLegend />
      <SelectField
        label="Route"
        required
        placeholder="Choose an active route"
        options={activeRoutes.map((item) => ({ value: item.id, label: item.slug }))}
        bind:value={routeId}
        onchange={clearRouteSelection}
      />
      <SelectField
        label="API key"
        required
        disabled={!availableKeys.length}
        placeholder={selectedRoute && !availableKeys.length ? 'No keys in this project' : 'Choose an API key'}
        options={availableKeys.map((key) => ({ value: key.id, label: `${key.name} · ${key.id.slice(0, 8)}` }))}
        bind:value={keyId}
      />
      <SelectField
        label="Operation"
        required
        disabled={!selectedRoute}
        placeholder="Choose an operation"
        options={(selectedRoute?.latest_revision.operations ?? []).map((item) => ({
          value: item,
          label: stateTitle(item)
        }))}
        bind:value={operation}
        onchange={clearSurfaceSelection}
      />
      <SelectField
        label="Surface"
        required
        disabled={!surfaces.length}
        placeholder="Choose a surface"
        options={surfaces.map((item) => ({ value: item.id, label: item.label }))}
        bind:value={surface}
      />
      {#if canStream}
        <SelectField label="Delivery mode" options={deliveryLabels} bind:value={delivery} />
      {/if}
      <div class="page-actions">
        {#if surface === 'openai-responses'}<CheckField
            label="Provider retains output"
            bind:checked={retainsOutput}
          />{/if}
        <Button
          variant="primary"
          type="submit"
          busy={preview.isFetching}
          disabled={!routeId || !keyId || !operation || !surface}
        >
          Preview guardrails
        </Button>
      </div>
    </form>
  </QueryView>
</section>

{#if submitted}
  <section class="section" aria-label="Preview result" aria-live="polite">
    {#if preview.data && !preview.isError}
      {@const result = preview.data}
      <h2>Serving release {result.release_sequence}</h2>
      <p class="section-help identifier">Release ID <code>{result.release_id}</code></p>
      {#if result.stale}
        <Callout tone="warning">
          A newer release has been published. This preview shows the release still serving here.
        </Callout>
      {/if}
      {#if result.partial_visibility}
        <Callout>{partialNotice}</Callout>
      {:else if result.static_compatible === false}
        <Callout tone="warning">The guardrail chain has a conflict on the selected surface.</Callout>
      {:else if result.static_compatible === true}
        <Callout>No static guardrail conflicts found for the selected surface.</Callout>
      {/if}
    {/if}
    <QueryTable
      query={preview}
      rows={previewRows}
      key={(row) => row.index}
      label="Guardrails in serving order"
      loading="Inspecting the serving release…"
      emptyTitle={preview.data?.partial_visibility
        ? 'No visible guardrails for this selection'
        : 'No guardrails apply to this selection'}
      emptyText={preview.data?.partial_visibility
        ? 'Some guardrails may still apply outside your visibility scope.'
        : 'Attach a guardrail policy to this route, project, or installation to inspect its serving order.'}
      columns={['Order', 'Policy and revision', 'Check and revision', 'Scope', 'Phase', 'Mode', 'Compatibility notes']}
    >
      {#snippet row(row)}
        {@const entry = row.entry}
        <td>{row.index + 1}</td>
        <td class="identifier"><code>{entry.policy_id}</code><br />Revision <code>{entry.policy_revision_id}</code></td>
        <td class="identifier"><code>{entry.guardrail_id}</code><br />Revision <code>{entry.revision_id}</code></td>
        <td>{scopeLabels[entry.scope]}</td>
        <td>{stateTitle(entry.phase)}</td>
        <td>{entry.mode === 'monitor' ? 'Monitor' : 'Enforce'}</td>
        <td>{entry.notes.map((note) => notes[note]).join(' ') || 'None'}</td>
      {/snippet}
    </QueryTable>
  </section>
{/if}

<style>
  .identifier code {
    overflow-wrap: anywhere;
    white-space: normal;
  }
</style>
