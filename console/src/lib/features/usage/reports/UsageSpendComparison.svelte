<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { formatBudget, formatCost } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import { presentUsageCompleteness } from './completenessPresentation.js';
  import type { UsageFilters } from '#lib/domain/usage/api.js';
  import { usageComparison, type UsageComparisonFilters } from '#lib/features/usage/usage.js';
  import { usageKeys } from '#lib/features/usage/usage.js';
  import { filterLabels } from './usageState.js';

  let { filters }: { filters: UsageFilters } = $props();

  const day = 86_400_000;
  const midnight = (date: string) => `${date}T00:00:00.000Z`;
  const today = () => new Date().toISOString().slice(0, 10);
  const daysBefore = (end: string, days: number) =>
    new Date(Date.parse(midnight(end)) - days * day).toISOString().slice(0, 10);

  function validRange(start: string, end: string) {
    const days = (Date.parse(midnight(end)) - Date.parse(midnight(start))) / day;
    return Number.isInteger(days) && days >= 1 && days <= 31 && end <= today();
  }

  function initialDates(current: UsageFilters) {
    const start = current.start.slice(0, 10);
    const end = current.end.slice(0, 10);
    const lastClosedEnd = today();
    const isMidnight = (value: string) => /T00:00:00(?:\.0+)?Z$/.test(value);
    return isMidnight(current.start) && isMidnight(current.end) && validRange(start, end)
      ? { start, end }
      : { start: daysBefore(lastClosedEnd, 7), end: lastClosedEnd };
  }

  let draft = $state({ start: '', end: '', project: '' });
  let applied = $state<UsageComparisonFilters | null>(null);
  let validation = $state('');

  $effect(() => {
    draft = { ...initialDates(filters), project: filters.project_id ?? '' };
    applied = null;
    validation = '';
  });

  const carriedFilters = $derived(
    Object.entries(filters).filter(([key, value]) => !['start', 'end', 'project_id'].includes(key) && Boolean(value))
  );
  const projects = createQuery(projectQueries.memberships);
  const comparison = createQuery(() => {
    const selected = applied;
    return {
      queryKey: usageKeys.comparison(selected),
      enabled: selected !== null,
      queryFn: ({ signal }) => (selected ? usageComparison(selected, signal) : null)
    };
  });

  function compare(event: SubmitEvent) {
    event.preventDefault();
    if (!draft.project || !validRange(draft.start, draft.end)) {
      validation = 'Select one project and 1 to 31 closed UTC days.';
      return;
    }
    validation = '';
    const start = midnight(draft.start);
    const end = midnight(draft.end);
    if (applied?.project_id === draft.project && applied.start === start && applied.end === end) {
      void comparison.refetch();
      return;
    }
    applied = { ...filters, project_id: draft.project, start, end };
  }

  function amount(value: string, currency: string | null) {
    return value === '0' ? formatCost(value, currency) : formatBudget(value, currency);
  }

  function signedAmount(value: string, currency: string | null) {
    if (value === '0') return amount(value, currency);
    if (value.startsWith('-')) return `−${amount(value.slice(1), currency)}`;
    return `+${amount(value, currency)}`;
  }

  function signedPercent(value: string | null) {
    if (value === null) return 'Not applicable';
    if (value === '0') return '0%';
    return value.startsWith('-') ? `−${value.slice(1)}%` : `+${value}%`;
  }
</script>

<section class="section" aria-labelledby="usage-comparison-title">
  <h2 id="usage-comparison-title">Compare estimated cost by route</h2>
  <p class="section-help">
    Comparison dates select closed UTC calendar days (end date excluded), unlike the local-time Usage filters.
  </p>
  <form class="filter-bar" onsubmit={compare}>
    <SelectField
      label="Project"
      placeholder="Select a project"
      options={(projects.data ?? []).map((project) => ({ value: project.id, label: project.name }))}
      required
      bind:value={draft.project}
    />
    <InputField label="From (UTC)" type="date" required bind:value={draft.start} />
    <InputField label="To (UTC, exclusive)" type="date" max={today()} required bind:value={draft.end} />
    <Button type="submit" variant="primary" busy={comparison.isFetching} disabled={projects.isPending}>Compare</Button>
  </form>
  {#if projects.isError}
    <QueryError query={projects} message={errorMessage(projects.error, 'Projects could not be loaded.')} />
  {:else if projects.data?.length === 0}
    <p class="section-help">No projects are available to compare.</p>
  {/if}
  {#if carriedFilters.length}
    <p class="section-help">Uses active Usage filters.</p>
    <dl class="detail-list">
      {#each carriedFilters as [key, value] (key)}
        <dt>{filterLabels[key]}</dt>
        <dd>{value}</dd>
      {/each}
    </dl>
  {/if}
  <FormErrorSummary message={validation} />

  {#if applied}
    <div class="results">
      <QueryView
        query={comparison}
        loading="Comparing usage…"
        failure={errorMessage(comparison.error, 'The comparison could not be loaded.')}
        retryLabel="Try again"
      >
        {#if comparison.data}
          {@const report = comparison.data}
          {@const project = projects.data?.find(({ id }) => id === applied?.project_id)}
          <p>
            Comparing estimated cost for <strong>
              {project?.name ?? applied?.project_id}
            </strong>
          </p>
          <div class="periods">
            {#each [{ title: 'Previous period', period: report.previous }, { title: 'Current period', period: report.current }] as { title, period } (title)}
              {@const evidence = presentUsageCompleteness(period.completeness)}
              <article class="card period">
                <h3>{title}</h3>
                <p>
                  {period.start.slice(0, 10)} to {period.end.slice(0, 10)} UTC (end excluded)
                </p>
                {#if evidence.kind === 'complete'}
                  <StatusBadge tone="success" label="Accounting complete" />
                {:else}
                  <StatusBadge tone="warning" label={evidence.title} />
                  <p>{evidence.detail}</p>
                {/if}
                <h4>Observed estimated cost</h4>
                {#each period.subtotals as subtotal (subtotal.currency)}
                  <p>
                    {amount(subtotal.estimated_cost, subtotal.currency)} ({subtotal.currency ?? 'unknown currency'})
                  </p>
                {:else}
                  {#if report.status === 'available' && report.currency}
                    <p>{amount('0', report.currency)} ({report.currency})</p>
                  {:else}
                    <p>No priced usage recorded.</p>
                  {/if}
                {/each}
              </article>
            {/each}
          </div>

          {#if report.status === 'available' && report.currency}
            <h3>Largest route spend changes ({report.currency})</h3>
            <QueryTable
              emptyText="Compare periods with recorded usage to see changes by route."
              rows={report.items}
              key={(item) => item.route}
              label="Route spend changes"
              caption="Up to 25 routes ranked by absolute estimated cost change"
              columns={[
                'Route',
                { label: 'Previous cost', num: true },
                { label: 'Current cost', num: true },
                { label: 'Change', num: true },
                { label: 'Percent change', num: true }
              ]}
            >
              {#snippet row(item)}
                <th scope="row">{item.route}</th>
                <td class="num">
                  {amount(item.previous_cost, report.currency)}
                </td>
                <td class="num">
                  {amount(item.current_cost, report.currency)}
                </td>
                <td class="num">
                  {signedAmount(item.change, report.currency)}
                </td>
                <td class="num">{signedPercent(item.percent_change)}</td>
              {/snippet}
            </QueryTable>
          {:else}
            <p role="status">
              <strong>Comparison unavailable.</strong>
              {#if report.status === 'incomplete'}
                Accounting or pricing is incomplete for at least one period.
              {:else if report.status === 'incompatible_currency'}
                The observed costs do not share one known currency.
              {:else}
                Neither period has recorded priced usage.
              {/if}
            </p>
          {/if}
        {/if}
      </QueryView>
    </div>
  {/if}
</section>

<style>
  .results {
    margin-top: 1rem;
  }
  .periods {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 18rem), 1fr));
    gap: 1rem;
    margin-block: 1rem 1.5rem;
  }
  .period {
    display: grid;
    align-content: start;
    justify-items: start;
    gap: var(--space-tight);
    padding: var(--pad-card);
  }
  .period h4 {
    margin-top: var(--space-tight);
    font-size: var(--text-body-sm);
    font-weight: 600;
  }
</style>
