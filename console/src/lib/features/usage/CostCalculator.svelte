<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import { stateTitle } from '#lib/format.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import CalculatorUsageFields from './CalculatorUsageFields.svelte';
  import { emptyCalculatorForm, quoteRequest } from './calculatorUsage';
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

  let form = $state(emptyCalculatorForm());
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
    ...projectQueries.memberships(),
    enabled: services.gatewayAvailable
  }));

  $effect(() => {
    if (!routes.data?.some((item) => item.slug === route))
      route = routes.data?.[0]?.slug ?? '';
  });
  $effect(() => {
    if (!form.providerId && providers.data?.[0])
      form.providerId = providers.data[0].id;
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
    const request = quoteRequest(form);
    if (!quoteAction.check(request)) return;
    await quoteAction.run(
      () => quoteUsage(request.value),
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
        bind:form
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
