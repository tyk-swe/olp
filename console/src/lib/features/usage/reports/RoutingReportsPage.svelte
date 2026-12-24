<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { projectOptions, routeSlugOptions } from '#lib/domain/options.js';
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { dateTimeLocalValue, formatInteger } from '#lib/format.js';
  import { preservedTime, timeOrder } from '#lib/listing/filters.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { defaultUsageState } from './usageState.js';
  import { selectorSavings, shadowExperiments, type RoutingReportFilters } from '#lib/features/usage/usage.js';
  import { usageKeys } from '#lib/features/usage/usage.js';
  const measurements = [
    ['Successful requests', 'successes'],
    ['Mean latency in milliseconds', 'mean_latency_ms'],
    ['Mean first byte in milliseconds', 'mean_first_byte_ms'],
    ['Input tokens', 'input_tokens'],
    ['Output tokens', 'output_tokens'],
    ['Estimated cost', 'estimated_cost'],
    ['Unpriced requests', 'unpriced_requests']
  ] as const;
  const access = useRole();
  const initial = defaultUsageState().filters;
  let start = $state(dateTimeLocalValue(initial.start));
  let end = $state(dateTimeLocalValue(initial.end));
  let route = $state('');
  let project = $state('');
  let error = $state('');
  let applied = $state<RoutingReportFilters>({ start: initial.start, end: initial.end });
  const canReadSavings = $derived(access.allows('GET /api/v1/usage/selector-savings'));
  const canReadShadows = $derived(access.allows('GET /api/v1/usage/shadow-experiments'));
  const savings = createQuery(() => ({
    queryKey: usageKeys.routing('savings', applied),
    queryFn: ({ signal }) => selectorSavings(applied, signal),
    placeholderData: keepPreviousData,
    enabled: canReadSavings
  }));
  const shadows = createQuery(() => ({
    queryKey: usageKeys.routing('shadows', applied),
    queryFn: ({ signal }) => shadowExperiments(applied, signal),
    placeholderData: keepPreviousData,
    enabled: canReadShadows
  }));
  function apply(event: SubmitEvent) {
    event.preventDefault();
    const first = preservedTime(start, applied.start);
    const last = preservedTime(end, applied.end);
    if (!first || !last || timeOrder(first) >= timeOrder(last)) {
      error = 'Choose an end time after the start';
      return;
    }
    error = '';
    applied = { start: first, end: last, route: route || undefined, project_id: project || undefined };
  }
</script>

<form class="card form-card" onsubmit={apply}>
  <InputField label="Start" required type="datetime-local" bind:value={start} />
  <InputField label="End" required type="datetime-local" bind:value={end} />
  <FormField label="Route">
    {#snippet control(attributes)}
      <EntityPicker {...attributes} source={routeSlugOptions} emptyLabel="All routes" bind:value={route} />
    {/snippet}
  </FormField>
  <FormField label="Project">
    {#snippet control(attributes)}
      <EntityPicker {...attributes} source={projectOptions} emptyLabel="All projects" bind:value={project} />
    {/snippet}
  </FormField>
  <div class="page-actions">
    <Button type="submit" variant="primary">Apply filters</Button>
  </div>
</form>
{#if error}<p class="inline-problem" role="alert">{error}</p>{/if}
{#if canReadSavings}
  <section class="section" aria-labelledby="selector-savings">
    <h2 id="selector-savings">Selector savings</h2>
    <QueryView
      query={savings}
      loading="Loading selector savings…"
      updating={savings.isPlaceholderData}
      keepOnRefreshError
      emptyWhen={!savings.isPlaceholderData && !savings.data?.items.length}
    >
      {#snippet empty()}
        <EmptyState title="No selector comparisons in this interval">
          Selector savings will appear once routing policies compare candidate targets during this interval.
        </EmptyState>
      {/snippet}
      <p class="section-help">
        Currency {savings.data?.currency ?? 'Unavailable'}
      </p>
      <ScrollTable label="Selector savings" busy={savings.isPlaceholderData}>
        <table class="data-table">
          <caption class="sr-only">Selector savings by route</caption>
          <thead>
            <tr>
              <th scope="col">Route</th>
              <th scope="col">Selector</th>
              <th scope="col">Compared / attempts</th>
              <th scope="col">Estimated cost</th>
              <th scope="col">Baseline cost</th>
              <th scope="col">Savings</th>
            </tr>
          </thead>
          <tbody>
            {#each savings.data?.items ?? [] as value (`${value.route}:${value.selector}`)}
              <tr>
                <td>{value.route}</td>
                <td>{value.selector}</td>
                <td>
                  {formatInteger(value.compared_attempts)} / {formatInteger(value.attempts)}
                </td>
                <td>
                  {value.compared_attempts ? value.estimated_cost : 'Unavailable'}
                </td>
                <td>
                  {value.compared_attempts ? value.baseline_cost : 'Unavailable'}
                </td>
                <td>
                  {value.compared_attempts ? value.savings : 'Unavailable'}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </ScrollTable>
    </QueryView>
  </section>
{/if}
{#if canReadShadows}
  <section class="section" aria-labelledby="shadow-comparisons">
    <h2 id="shadow-comparisons">Shadow comparisons</h2>
    <QueryView
      query={shadows}
      loading="Loading shadow comparisons…"
      updating={shadows.isPlaceholderData}
      keepOnRefreshError
      emptyWhen={!shadows.isPlaceholderData && !shadows.data?.items.length}
    >
      {#snippet empty()}
        <EmptyState title="No shadow comparisons in this interval">
          Shadow comparisons will appear once mirrored traffic runs during this interval.
        </EmptyState>
      {/snippet}
      <p class="section-help">
        Currency {shadows.data?.currency ?? 'Unavailable'}
      </p>
      {#each shadows.data?.items ?? [] as value (`${value.route}:${value.provider_id}:${value.upstream_model}`)}
        <article class="comparison">
          <h3>{value.route} · {value.upstream_model}</h3>
          <p class="section-help">
            {formatInteger(value.pairs)} mirrored pairs · {value.provider_id}
          </p>
          <ScrollTable label={`Shadow comparison for ${value.route}`} busy={shadows.isPlaceholderData}>
            <table class="data-table">
              <caption class="sr-only">
                Primary and shadow measurements for {value.route}
              </caption>
              <thead>
                <tr>
                  <th scope="col">Measurement</th>
                  <th scope="col">Primary</th>
                  <th scope="col">Shadow</th>
                </tr>
              </thead>
              <tbody>
                {#each measurements as [label, key] (key)}
                  <tr>
                    <th scope="row">{label}</th>
                    <td>{value.primary[key] ?? 'Unavailable'}</td>
                    <td>{value.shadow[key] ?? 'Unavailable'}</td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </ScrollTable>
        </article>
      {/each}
    </QueryView>
  </section>
{/if}

<style>
  .comparison {
    margin-top: 1.5rem;
  }
  .comparison :global(.scroll-table) {
    margin-top: 0.75rem;
  }
</style>
