<script lang="ts">
  import { untrack } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import QueryError from '#lib/components/QueryError.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import StatusAnnouncer from '#lib/components/StatusAnnouncer.svelte';
  import { stateTitle } from '#lib/format.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { formProblem, wholeNumber } from '#lib/editing/validation.js';
  import CalculatorUsageFields from './CalculatorUsageFields.svelte';
  import { emptyCalculatorForm, quoteRequest } from './calculatorUsage.js';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { selectActiveRoutes, routeQueries } from '#lib/domain/routes/api.js';
  import { simulateRouting } from '#lib/domain/routes/simulation.js';
  import { decisionRows } from '#lib/features/routes/routing/routingExplanation.js';
  import type { ExplanationRow } from '#lib/features/routes/routing/routingExplanation.js';
  import { quoteUsage, type PricingQuote } from './quote.js';
  import { providerQueries } from '#lib/domain/providers/api.js';

  const id = $props.id();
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
  let quoteRevision = $state(0);
  const quoteAction = useAction();

  const quoteAnnouncement = $derived.by(() => {
    if (!quoteResult) return '';
    const costSummary = quoteResult.cost
      ? `${quoteResult.cost}${quoteResult.currency ? ` ${quoteResult.currency}` : ''}`
      : 'Unpriced';
    const base = `Quote calculated: ${costSummary}.`;
    return quoteResult.complete ? base : `${base} Some dimensions have no rate.`;
  });

  const routes = createQuery(() => ({ ...routeQueries.all(), select: selectActiveRoutes }));
  const providers = createQuery(providerQueries.all);
  const projects = createQuery(projectQueries.memberships);

  const routeInputKey = $derived(`${route}\0${routeInput}\0${routeOutput}`);
  const usageFormKey = $derived(JSON.stringify(form));

  $effect(() => {
    if (!routes.data?.some((item) => item.slug === route)) route = routes.data?.[0]?.slug ?? '';
  });
  $effect(() => {
    if (!form.providerId && providers.data?.[0]) form.providerId = providers.data[0].id;
  });
  $effect(() => {
    void routeInputKey;
    untrack(() => {
      routeResult = null;
      routeAction.cancel();
    });
  });
  $effect(() => {
    void usageFormKey;
    untrack(() => {
      quoteResult = null;
      quoteAction.cancel();
    });
  });

  async function simulate() {
    if (routes.isPending || routes.isError) return;
    routeResult = null;
    if (!route) {
      routeAction.check(formProblem('Choose a route.'));
      return;
    }
    const inputTrimmed = routeInput.trim();
    if (inputTrimmed) {
      const error = wholeNumber(inputTrimmed, {}, 'Input tokens must be a non-negative whole number.');
      if (error) {
        routeAction.check(formProblem(error));
        return;
      }
    }
    const outputTrimmed = routeOutput.trim();
    if (outputTrimmed) {
      const error = wholeNumber(outputTrimmed, {}, 'Output token limit must be a non-negative whole number.');
      if (error) {
        routeAction.check(formProblem(error));
        return;
      }
    }
    await routeAction.run(
      (signal) =>
        simulateRouting(
          {
            route,
            surface: 'openai',
            mode: 'streaming',
            estimatedInputTokens: inputTrimmed ? Number(inputTrimmed) : null,
            maxOutputTokensOverride: outputTrimmed ? Number(outputTrimmed) : null
          },
          signal
        ),
      (value) => {
        routeResult = decisionRows(
          value,
          new Map((providers.data ?? []).map((provider) => [provider.id, provider.name]))
        );
      }
    );
  }

  async function runQuote() {
    if (providers.isPending || providers.isError) return;
    quoteResult = null;
    const request = quoteRequest(form);
    if (!quoteAction.check(request)) return;
    await quoteAction.run(
      (signal) => quoteUsage(request.value, signal),
      (value) => {
        quoteResult = value;
        quoteRevision += 1;
      }
    );
  }
</script>

<section class="card calculator stack" aria-labelledby="calculator-title">
  <h2 class="sr-only" id="calculator-title">Cost calculator</h2>
  <SegmentedRadioGroup
    label="Calculator mode"
    name="calculator-mode"
    value={mode}
    items={modes}
    onChange={(value) => (mode = value === 'usage' ? 'usage' : 'route')}
  />

  {#if mode === 'route'}
    {#if routes.isPending}
      <Skeleton label="Loading routes…" rows={2} />
    {/if}
    <QueryError query={routes} />
    <form
      class="route-form stack"
      onsubmit={(event) => {
        event.preventDefault();
        void simulate();
      }}
    >
      <div class="form-grid">
        <SelectField
          label="Route"
          options={(routes.data ?? []).map((option) => ({ value: option.slug, label: option.slug }))}
          full
          bind:value={route}
        />
        <InputField label="Input tokens" inputmode="numeric" placeholder="Counted estimate" bind:value={routeInput} />
        <InputField
          label="Output token limit"
          inputmode="numeric"
          placeholder="Default reply allowance"
          bind:value={routeOutput}
        />
      </div>
      <FormActions
        submit="Simulate"
        busyLabel="Simulating…"
        busy={routeAction.busy}
        disabled={routes.isPending || routes.isError}
      />
    </form>
    <FieldError id={`${id}-route-error`} message={routeAction.error} />
    {#if routeResult}
      <QueryTable
        emptyText="Select a route and enter usage to compare target costs."
        rows={routeResult}
        key={(item) => item.key}
        label="Simulated target costs"
        filtering={Boolean(routeResult)}
        itemLabel={['target', 'targets']}
        columns={['Target', 'Eligible', { label: 'Minimum', num: true }, { label: 'Maximum', num: true }]}
      >
        {#snippet row(item)}
          <td>
            {item.title}<small>
              {item.credentialSlotId ?? 'Connection authentication'}
            </small>
          </td><td>
            {item.eligible ? 'Yes' : item.reason ? stateTitle(item.reason) : 'No'}
          </td><td class="num">
            {item.estimatedCost ? `${item.estimatedCost.minimum} ${item.estimatedCost.currency}` : '—'}
          </td><td class="num">
            {item.estimatedCost ? `${item.estimatedCost.maximum} ${item.estimatedCost.currency}` : '—'}
          </td>
        {/snippet}
      </QueryTable>
    {/if}
  {:else}
    {#if providers.isPending}
      <Skeleton label="Loading providers…" rows={2} />
    {/if}
    <QueryError query={providers} />
    <CalculatorUsageFields
      bind:form
      providers={providers.data ?? []}
      projects={projects.data ?? []}
      projectsQuery={projects}
      busy={quoteAction.busy}
      disabled={providers.isPending || providers.isError}
      onSubmit={runQuote}
    />
    <FieldError id={`${id}-quote-error`} message={quoteAction.error} />
    <StatusAnnouncer message={quoteAnnouncement} revision={quoteRevision} />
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
            {quoteResult.commitment.amount} per {quoteResult.commitment.period}
          </dd>{/if}
        {#if quoteResult.components.length}<dt>Components</dt>
          <dd>{quoteResult.components.join(', ')}</dd>{/if}
        {#if !quoteResult.complete}<dt>Completeness</dt>
          <dd>Some dimensions have no rate.</dd>{/if}
      </dl>
    {/if}
  {/if}
</section>

<style>
  .calculator {
    min-width: 0;
    margin-top: 1.5rem;
    padding: var(--pad-card);
  }
  .calculator :global(.scroll-table),
  .calculator .detail-list {
    margin-top: 0;
  }
</style>
