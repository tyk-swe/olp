<script lang="ts">
  import { untrack } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { stateTitle } from '#lib/format.js';
  import { selectActiveRoutes, routeQueries } from '#lib/domain/routes/api.js';
  import type { components } from '#lib/management/schema.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { getGuardrailPreview, listPolicies, type Policy, type PreviewEntry, type PreviewSelection } from './api';
  import { combinedQuery } from './combinedQuery';
  import { createGuardrailNameResolver } from './nameResolver';
  import { scopeLabels } from './scopeLabels';
  import { guardrailKeys, guardrailQueries, type Definition } from '#lib/domain/guardrails/api.js';
  import { apiKeyQueries } from '#lib/domain/api-keys/api.js';

  let {
    definitions: providedDefinitions,
    policies: providedPolicies,
    initialRouteId = '',
    initialKeyId = '',
    compact = false
  }: {
    definitions?: readonly Definition[];
    policies?: readonly Policy[];
    initialRouteId?: string;
    initialKeyId?: string;
    compact?: boolean;
  } = $props();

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

  const access = useRole();
  const routes = createQuery(routeQueries.all);
  const keys = createQuery(apiKeyQueries.all);
  const dialects = createQuery(routeQueries.dialects);
  const definitionsQuery = createQuery(() => ({
    ...guardrailQueries.definitions(),
    enabled: providedDefinitions === undefined && access.allows('GET /api/v1/guardrails'),
    retry: false
  }));
  const policiesQuery = createQuery(() => ({
    queryKey: guardrailKeys.policies(),
    queryFn: ({ signal }) => listPolicies(signal),
    enabled: providedPolicies === undefined && access.allows('GET /api/v1/guardrail-policies'),
    retry: false
  }));
  const resolver = $derived(
    createGuardrailNameResolver(
      providedDefinitions ?? definitionsQuery.data ?? [],
      providedPolicies ?? policiesQuery.data?.items ?? []
    )
  );
  let routeId = $state(untrack(() => initialRouteId));
  let keyId = $state(untrack(() => initialKeyId));
  let operation = $state('');
  let surface = $state('');
  let delivery = $state<PreviewSelection['mode']>('unary');
  let retainsOutput = $state(false);
  let showIds = $state(false);
  let submitted = $state<PreviewSelection | null>(null);
  let prefilledRouteFromKey = $state(false);

  const activeRoutes = $derived(selectActiveRoutes(routes.data ?? []));
  $effect(() => {
    if (prefilledRouteFromKey || routeId || !initialKeyId || !keys.data || !activeRoutes.length) return;
    const matchedKey = keys.data.find((item) => item.id === initialKeyId);
    if (!matchedKey) return;
    const matchedRoute = activeRoutes.find((item) => item.project_id === (matchedKey.project_id ?? null));
    if (matchedRoute) {
      routeId = matchedRoute.id;
      prefilledRouteFromKey = true;
    }
  });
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
  const previewStatus = $derived.by(() => {
    if (!submitted || preview.isFetching || preview.isError || !preview.data) return '';
    const count = preview.data.entries.length;
    return `Preview complete. Serving release ${preview.data.release_sequence} with ${count} ${count === 1 ? 'guardrail' : 'guardrails'}.`;
  });
</script>

<section
  class="section"
  class:compact
  aria-labelledby={compact ? undefined : 'preview-heading'}
  aria-label={compact ? 'Preview serving order' : undefined}
>
  {#if !compact}<h2 id="preview-heading">Preview guardrails before dispatch</h2>{/if}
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

<p class="sr-only" role="status" aria-atomic="true">{previewStatus}</p>

{#if submitted}
  <section class="section" aria-label="Preview result">
    {#if preview.data && !preview.isError}
      {@const result = preview.data}
      <div class="preview-header">
        <h2>Serving release {result.release_sequence}</h2>
        <CheckField label="Show IDs" bind:checked={showIds} />
      </div>
      {#if showIds}
        <p class="section-help identifier release-id">
          Release ID <code>{result.release_id}</code>
          <CopyButton value={result.release_id} label="Copy ID" context={`release ${result.release_id}`} />
        </p>
      {/if}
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
        {@const policy = resolver.resolvePolicy(entry.policy_id, entry.policy_revision_id)}
        {@const check = resolver.resolveCheck(entry.guardrail_id, entry.revision_id)}
        <td>{row.index + 1}</td>
        <td>
          <strong>{policy.name}</strong>
          {#if policy.revision != null}<br /><span class="muted">Rev {policy.revision}</span>{/if}
          {#if showIds}
            <div class="identifier muted">
              <code>{entry.policy_id}</code><br />
              <code>{entry.policy_revision_id}</code>
            </div>
          {/if}
        </td>
        <td>
          <strong>{check.name}</strong>
          {#if check.revision != null}<br /><span class="muted">Rev {check.revision}</span>{/if}
          {#if showIds}
            <div class="identifier muted">
              <code>{entry.guardrail_id}</code><br />
              <code>{entry.revision_id}</code>
            </div>
          {/if}
        </td>
        <td>{scopeLabels[entry.scope]}</td>
        <td>{stateTitle(entry.phase)}</td>
        <td>{entry.mode === 'monitor' ? 'Monitor' : 'Enforce'}</td>
        <td>{entry.notes.map((note) => notes[note]).join(' ') || 'None'}</td>
      {/snippet}
    </QueryTable>
  </section>
{/if}

<style>
  .preview-header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem 1rem;
  }

  .release-id {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
  }

  .identifier {
    margin-top: 0.25rem;
    font-size: var(--text-caption);
  }

  .identifier code {
    overflow-wrap: anywhere;
    white-space: normal;
  }
</style>
