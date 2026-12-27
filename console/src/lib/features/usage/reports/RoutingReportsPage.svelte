<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import EntityName from '#lib/components/EntityName.svelte';
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import { providerLookup } from '#lib/domain/entityLookup.svelte.js';
  import { projectOptions, routeSlugOptions } from '#lib/domain/options.js';
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { SECTION_COPY, SECTIONS } from '#lib/copy/glossary.js';
  import { dateTimeLocalValue, formatCost, formatInteger, stateTitle } from '#lib/format.js';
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
  const providers = providerLookup(() => canReadShadows);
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

  function formatMeasurement(
    key: (typeof measurements)[number][1],
    raw: number | string | null | undefined,
    currency: string | null | undefined
  ): string {
    if (raw == null) return 'Unavailable';
    if (key === 'estimated_cost') return formatCost(String(raw), currency);
    return formatInteger(raw);
  }
</script>

<form class="card form-card" onsubmit={apply}>
  <DateTimeField label="Start" required bind:value={start} />
  <DateTimeField label="End" required bind:value={end} />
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
<FormErrorSummary message={error} />
{#if canReadSavings}
  <section class="section" aria-labelledby="selector-savings">
    <h2 id="selector-savings">{SECTIONS.routingSavings}</h2>
    <QueryTable
      emptyText={SECTION_COPY.routingSavings.emptyText}
      query={savings}
      rows={savings.data?.items}
      key={(value) => `${value.route}:${value.selector}`}
      loading={SECTION_COPY.routingSavings.loading}
      updating={savings.isPlaceholderData}
      busy={savings.isPlaceholderData}
      keepOnRefreshError
      emptyTitle={SECTION_COPY.routingSavings.emptyTitle}
      label={SECTIONS.routingSavings}
      caption={SECTION_COPY.routingSavings.caption}
      columns={[
        'Route',
        SECTION_COPY.routingSavings.strategyColumn,
        'Compared / attempts',
        'Estimated cost',
        'Baseline cost',
        'Savings'
      ]}
    >
      {#snippet before()}
        <p class="section-help">
          Currency {savings.data?.currency ?? 'Unavailable'}
        </p>
      {/snippet}
      {#snippet row(value)}
        <td>{value.route}</td>
        <td>{stateTitle(value.selector)}</td>
        <td>
          {formatInteger(value.compared_attempts)} / {formatInteger(value.attempts)}
        </td>
        <td>
          {value.compared_attempts ? formatCost(value.estimated_cost, savings.data?.currency) : 'Unavailable'}
        </td>
        <td>
          {value.compared_attempts ? formatCost(value.baseline_cost, savings.data?.currency) : 'Unavailable'}
        </td>
        <td>
          {value.compared_attempts ? formatCost(value.savings, savings.data?.currency) : 'Unavailable'}
        </td>
      {/snippet}
    </QueryTable>
  </section>
{/if}
{#if canReadShadows}
  <section class="section" aria-labelledby="shadow-comparisons">
    <h2 id="shadow-comparisons">{SECTION_COPY.routingSavings.shadowHeading}</h2>
    <QueryView
      query={shadows}
      loading={SECTION_COPY.routingSavings.shadowLoading}
      updating={shadows.isPlaceholderData}
      keepOnRefreshError
      emptyWhen={!shadows.isPlaceholderData && !shadows.data?.items.length}
    >
      {#snippet empty()}
        <EmptyState title={SECTION_COPY.routingSavings.shadowEmptyTitle}>
          {SECTION_COPY.routingSavings.shadowEmptyText}
        </EmptyState>
      {/snippet}
      <p class="section-help">
        Currency {shadows.data?.currency ?? 'Unavailable'}
      </p>
      {#each shadows.data?.items ?? [] as value (`${value.route}:${value.provider_id}:${value.upstream_model}`)}
        <article class="comparison">
          <h3>{value.route} · {value.upstream_model}</h3>
          <p class="section-help">
            {formatInteger(value.pairs)} mirrored pairs · <EntityName
              id={value.provider_id}
              lookup={providers}
              inline
            />
          </p>
          <QueryTable
            emptyText="Shadow results appear once this route has comparison data."
            rows={measurements}
            key={([, key]) => key}
            busy={shadows.isPlaceholderData}
            label={`Shadow comparison for ${value.route}`}
            caption={`Primary and shadow measurements for ${value.route}`}
            columns={['Measurement', 'Primary', 'Shadow']}
          >
            {#snippet row([label, key])}
              <th scope="row">{label}</th>
              <td>{formatMeasurement(key, value.primary[key], shadows.data?.currency)}</td>
              <td>{formatMeasurement(key, value.shadow[key], shadows.data?.currency)}</td>
            {/snippet}
          </QueryTable>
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
