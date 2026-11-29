<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import { stateTitle } from '#lib/format.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import CalculatorUsageFields from './CalculatorUsageFields.svelte';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { selectActiveRoutes } from '#lib/domain/routes/activeRoutes.js';
  import { routeQueries } from '#lib/domain/routes/queries.js';
  import { simulateRouting, decisionRows } from '#lib/features/routes/index.js';
  import type { ExplanationRow } from '#lib/features/routes/index.js';
  import { quoteUsage, type PricingQuote } from '#lib/features/usage/quote.js';
  import { providerQueries } from '#lib/domain/providers/queries.js';

  const services = useServiceCapabilities();
  const modes = [
    { value: 'route', label: 'Route' },
    { value: 'usage', label: 'Usage' }
  ];

  let mode = $state<'route' | 'usage'>('route');

  let route = $state('');
  let routeInput = $state('');
  let routeOutput = $state('');
  let routeResult = $state<ExplanationRow[] | null>(null);
  const routeAction = useAction();

  let providerId = $state('');
  let model = $state('');
  let operation = $state('generation');
  let inputTokens = $state('');
  let outputTokens = $state('');
  let cachedInputTokens = $state('');
  let cacheWriteTokens = $state('');
  let cacheWrite5mTokens = $state('');
  let cacheWrite1hTokens = $state('');
  let audioInputTokens = $state('');
  let cachedAudioInputTokens = $state('');
  let audioOutputTokens = $state('');
  let imageInputTokens = $state('');
  let cachedImageInputTokens = $state('');
  let imageOutputTokens = $state('');
  let toolCalls = $state<{ name: string; count: string }[]>([]);
  let mediaUnits = $state('');
  let batch = $state(false);
  let successful = $state(true);
  let startedAt = $state('');
  let projectId = $state('');
  let quoteResult = $state<PricingQuote | null>(null);
  const quoteAction = useAction();

  const routes = createQuery(() => ({
    ...routeQueries.all(),
    enabled: services.gatewayAvailable,
    select: selectActiveRoutes
  }));
  const providers = createQuery(() => ({
    ...providerQueries.all(),
    enabled: services.gatewayAvailable
  }));
  const projects = createQuery(() => ({
    ...projectQueries.all(),
    enabled: services.gatewayAvailable
  }));

  $effect(() => {
    if (!routes.data?.some((item) => item.slug === route))
      route = routes.data?.[0]?.slug ?? '';
  });
  $effect(() => {
    if (!providerId && providers.data?.[0]) providerId = providers.data[0].id;
  });

  async function simulate() {
    routeResult = null;
    if (!route) {
      routeAction.check(formProblem('Choose a route.'));
      return;
    }
    await routeAction.run(
      () =>
        simulateRouting({
          route,
          surface: 'openai',
          mode: 'streaming',
          estimatedInputTokens: routeInput.trim() ? Number(routeInput) : null,
          maxOutputTokensOverride: routeOutput.trim()
            ? Number(routeOutput)
            : null
        }),
      (value) => {
        routeResult = decisionRows(
          value,
          new Map(
            (providers.data ?? []).map((provider) => [
              provider.id,
              provider.name
            ])
          )
        );
      }
    );
  }

  async function runQuote() {
    quoteResult = null;
    if (!providerId || !model.trim()) {
      quoteAction.check(formProblem('Choose a provider and name the model.'));
      return;
    }
    const usage: Record<string, unknown> = {};
    const tokens: [string, string][] = [
      ['input_tokens', inputTokens],
      ['output_tokens', outputTokens],
      ['cached_input_tokens', cachedInputTokens],
      ['cache_write_input_tokens', cacheWriteTokens],
      ['cache_write_5m_input_tokens', cacheWrite5mTokens],
      ['cache_write_1h_input_tokens', cacheWrite1hTokens],
      ['audio_input_tokens', audioInputTokens],
      ['cached_audio_input_tokens', cachedAudioInputTokens],
      ['audio_output_tokens', audioOutputTokens],
      ['image_input_tokens', imageInputTokens],
      ['cached_image_input_tokens', cachedImageInputTokens],
      ['image_output_tokens', imageOutputTokens]
    ];
    for (const [key, raw] of tokens) {
      if (raw.trim()) usage[key] = Math.max(0, Math.trunc(Number(raw)));
    }
    const total = (key: string) => Number(usage[key] ?? 0);
    const cached = total('cached_input_tokens');
    const cachedAudio = total('cached_audio_input_tokens');
    const cachedImage = total('cached_image_input_tokens');
    const audio = total('audio_input_tokens');
    const image = total('image_input_tokens');
    const writes = total('cache_write_input_tokens');
    const inputs = cached + writes + audio - cachedAudio + image - cachedImage;
    const outputs = total('audio_output_tokens') + total('image_output_tokens');
    if (
      inputs > total('input_tokens') ||
      outputs > total('output_tokens') ||
      cachedAudio > audio ||
      cachedImage > image ||
      cachedAudio + cachedImage > cached ||
      total('cache_write_5m_input_tokens') +
        total('cache_write_1h_input_tokens') >
        writes
    ) {
      quoteAction.check(
        formProblem('Token shares must fit inside the input and output totals.')
      );
      return;
    }
    const namedCalls = Map.groupBy(
      toolCalls.filter((row) => row.name.trim()),
      (row) => row.name.trim()
    );
    if (namedCalls.size)
      usage.tool_calls = Object.fromEntries(
        Array.from(namedCalls, ([name, rows]) => [
          name,
          rows.reduce(
            (sum, row) =>
              sum + Math.max(1, Math.trunc(Number(row.count || '1'))),
            0
          )
        ])
      );
    if (mediaUnits.trim()) usage.media_units = mediaUnits.trim();
    if (batch) usage.batch = true;
    await quoteAction.run(
      () =>
        quoteUsage({
          provider_id: providerId,
          model: model.trim(),
          operation,
          usage: usage as never,
          started_at: startedAt ? new Date(startedAt).toISOString() : undefined,
          successful,
          project_id: projectId || null
        }),
      (value) => {
        quoteResult = value;
      }
    );
  }
</script>

{#if services.gatewayAvailable}
  <section class="card calculator" aria-labelledby="calculator-title">
    <h2 class="sr-only" id="calculator-title">Cost calculator</h2>
    <p class="section-help">
      Estimate the cost range of a route's attempts, or price usage numbers the
      same way accounting records them.
    </p>
    <SegmentedRadioGroup
      label="Calculator mode"
      name="calculator-mode"
      value={mode}
      items={modes}
      onChange={(value) => (mode = value === 'usage' ? 'usage' : 'route')}
    />

    {#if mode === 'route'}
      <form
        class="route-form"
        onsubmit={(event) => {
          event.preventDefault();
          void simulate();
        }}
      >
        <div class="form-grid">
          <label class="form-field full">
            Route
            <select bind:value={route}>
              {#each routes.data ?? [] as option (option.id)}<option
                  value={option.slug}
                >
                  {option.slug}
                </option>{/each}
            </select>
          </label>
          <label class="form-field">
            Input tokens
            <input
              bind:value={routeInput}
              inputmode="numeric"
              placeholder="Counted estimate"
            />
          </label>
          <label class="form-field">
            Output token limit
            <input
              bind:value={routeOutput}
              inputmode="numeric"
              placeholder="Default reply allowance"
            />
          </label>
        </div>
        <div class="form-actions">
          <button
            class="button button-primary"
            type="submit"
            disabled={routeAction.busy}
            aria-busy={routeAction.busy}
          >
            {routeAction.busy ? 'Simulating…' : 'Simulate'}
          </button>
        </div>
      </form>
      {#if routeAction.error}<p class="field-error" role="alert">
          {routeAction.error}
        </p>{/if}
      {#if routeResult}
        <ScrollTable label="Simulated target costs">
          <table class="data-table">
            <thead>
              <tr>
                <th scope="col">Target</th><th scope="col">Eligible</th><th
                  class="num"
                  scope="col"
                >
                  Minimum
                </th><th class="num" scope="col">Maximum</th>
              </tr>
            </thead>
            <tbody>
              {#each routeResult as row (row.key)}<tr>
                  <td>
                    {row.title}<small>
                      {row.credentialSlotId ?? 'Connection authentication'}
                    </small>
                  </td><td>
                    {row.eligible
                      ? 'Yes'
                      : row.reason
                        ? stateTitle(row.reason)
                        : 'No'}
                  </td><td class="num">
                    {row.estimatedCost
                      ? `${row.estimatedCost.minimum} ${row.estimatedCost.currency}`
                      : '—'}
                  </td><td class="num">
                    {row.estimatedCost
                      ? `${row.estimatedCost.maximum} ${row.estimatedCost.currency}`
                      : '—'}
                  </td>
                </tr>{/each}
            </tbody>
          </table>
        </ScrollTable>
      {/if}
    {:else}
      <CalculatorUsageFields
        bind:providerId
        bind:model
        bind:operation
        bind:inputTokens
        bind:outputTokens
        bind:cachedInputTokens
        bind:cacheWriteTokens
        bind:cacheWrite5mTokens
        bind:cacheWrite1hTokens
        bind:audioInputTokens
        bind:cachedAudioInputTokens
        bind:audioOutputTokens
        bind:imageInputTokens
        bind:cachedImageInputTokens
        bind:imageOutputTokens
        bind:mediaUnits
        bind:startedAt
        bind:projectId
        bind:batch
        bind:successful
        bind:toolCalls
        providers={providers.data ?? []}
        projects={projects.data ?? []}
        busy={quoteAction.busy}
        onSubmit={runQuote}
      />
      {#if quoteAction.error}<p class="field-error" role="alert">
          {quoteAction.error}
        </p>{/if}
      {#if quoteResult}
        <dl class="detail-list" aria-label="Quote">
          <dt>Cost</dt>
          <dd>{quoteResult.cost ?? 'Unpriced'} {quoteResult.currency ?? ''}</dd>
          <dt>List cost</dt>
          <dd>{quoteResult.list_cost ?? '—'}</dd>
          <dt>Charge</dt>
          <dd>{quoteResult.charge ?? '—'}</dd>
          {#if quoteResult.commitment}<dt>Commitment</dt>
            <dd>
              {quoteResult.commitment.amount} per {quoteResult.commitment
                .period}
            </dd>{/if}
          {#if quoteResult.components.length}<dt>Components</dt>
            <dd>{quoteResult.components.join(', ')}</dd>{/if}
          {#if !quoteResult.complete}<dt>Completeness</dt>
            <dd>Some dimensions have no rate.</dd>{/if}
        </dl>
      {/if}
    {/if}
  </section>
{/if}

<style>
  .calculator {
    display: grid;
    min-width: 0;
    gap: var(--space);
    margin-top: 1.5rem;
    padding: var(--pad-card);
  }
  .route-form {
    display: grid;
    gap: var(--space);
  }
  .calculator :global(.scroll-table),
  .calculator .detail-list {
    margin-top: 0;
  }
  td small {
    display: block;
    color: var(--foreground-muted);
  }
</style>
