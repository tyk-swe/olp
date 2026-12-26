<script lang="ts">
  import { page } from '$app/state';
  import { resolve } from '$app/paths';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { apiKeyOptions, providerOptions, routeSlugOptions } from '#lib/domain/options.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { errorMessage, type CursorPage } from '#lib/management/http.js';
  import { BATCH_JOB_STATES, batchJobTone } from './batchJobListState.js';
  import type { BatchJob } from './api.js';
  import type { BatchJobListState } from './batchJobListState.js';

  let {
    listState = $bindable(),
    problem,
    blocked,
    query,
    onApply,
    onClear
  }: {
    listState: BatchJobListState;
    problem: string | null;
    blocked: boolean;
    query: CreateQueryResult<CursorPage<BatchJob>>;
    onApply: (event: SubmitEvent) => void;
    onClear: () => void;
  } = $props();

  const items = $derived(query.data?.items ?? []);
  const empty = $derived(!query.isPlaceholderData && items.length === 0 && listState.history.length === 0);
  const stateOptions = $derived([
    ...(listState.jobState && !(BATCH_JOB_STATES as readonly string[]).includes(listState.jobState)
      ? [{ value: listState.jobState, label: listState.jobState }]
      : []),
    ...BATCH_JOB_STATES.map((value) => ({ value, label: stateTitle(value) }))
  ]);

  function guardrailLabel(job: BatchJob): string {
    const summary = job.guardrail_summary;
    if (!summary) return 'Not scanned';
    if (summary.flagged_lines === 0) return `${summary.scanned_lines} passed`;
    return `${summary.flagged_lines} flagged (${stateTitle(summary.action)})`;
  }

  function guardrailTone(job: BatchJob): 'success' | 'warning' | 'danger' | 'neutral' {
    const summary = job.guardrail_summary;
    if (!summary) return 'neutral';
    if (summary.blocked_lines > 0) return 'danger';
    if (summary.dropped_lines > 0 || summary.redacted_lines > 0 || summary.flagged_lines > 0) return 'warning';
    return 'success';
  }
</script>

<form class="card filter-bar filters" aria-label="Batch job filters" onsubmit={onApply}>
  <FormField label="Route">
    {#snippet control(attributes)}
      <EntityPicker {...attributes} source={routeSlugOptions} emptyLabel="All routes" bind:value={listState.route} />
    {/snippet}
  </FormField>
  <SelectField label="State" placeholder="All states" options={stateOptions} bind:value={listState.jobState} />
  <FormField label="API key">
    {#snippet control(attributes)}
      <EntityPicker {...attributes} source={apiKeyOptions} emptyLabel="All keys" bind:value={listState.apiKeyId} />
    {/snippet}
  </FormField>
  <FormField label="Provider">
    {#snippet control(attributes)}
      <EntityPicker
        {...attributes}
        source={providerOptions}
        emptyLabel="All providers"
        bind:value={listState.providerId}
      />
    {/snippet}
  </FormField>
  <FormActions submit="Apply filters" onCancel={onClear} cancelLabel="Clear" />
</form>

{#if problem}
  <div class="job-problem">
    <Callout tone="danger">{problem}</Callout>
  </div>
{/if}

{#if !blocked}
  <div class="job-results">
    <QueryTable
      {query}
      rows={items}
      key={(job) => job.id}
      label="Batch job results"
      loading="Loading batch jobs…"
      columns={[
        'Route / operation',
        'Provider',
        'State',
        'Item counts',
        'Guardrails',
        'Created',
        'Updated',
        { label: 'Actions', hidden: true }
      ]}
      caption="Asynchronous batch jobs"
      emptyTitle="No matching batch jobs"
      emptyText="Adjust your filters or submit a batch request through the gateway to monitor jobs here."
      emptyWhen={empty}
      failure={errorMessage(query.error, 'Batch jobs are unavailable.')}
      busy={query.isPlaceholderData}
      pages={empty ? undefined : { state: listState, next: query.data?.nextCursor, label: 'Batch job pages' }}
    >
      {#snippet row(job)}
        <td>
          <strong>{job.route}</strong>
          <small>{stateTitle(job.line_operation)}{job.parent_job_id ? ' · Retry' : ''}</small>
        </td>
        <td>
          {job.provider_name}
          <small>{job.upstream_model || stateTitle(job.adapter)}</small>
        </td>
        <td>
          <StatusBadge label={stateTitle(job.state)} tone={batchJobTone(job.state)} />
        </td>
        <td class="counts-cell">
          <span>{job.counts.succeeded} ok</span>
          {#if job.counts.errored > 0}
            <span class="count-err">{job.counts.errored} err</span>
          {/if}
          {#if job.counts.cancelled > 0}
            <span class="count-muted">{job.counts.cancelled} cancelled</span>
          {/if}
          {#if job.counts.expired > 0}
            <span class="count-muted">{job.counts.expired} expired</span>
          {/if}
          {#if job.counts.expected != null}
            <small class="count-muted">{job.counts.settled} / {job.counts.expected} settled</small>
          {/if}
        </td>
        <td>
          <StatusBadge label={guardrailLabel(job)} tone={guardrailTone(job)} />
        </td>
        <td>{formatDate(job.created_at)}</td>
        <td>{formatDate(job.updated_at)}</td>
        <td class="job-action">
          <a
            class="button button-secondary button-sm"
            href={resolve(`batch-jobs/${job.id}${page.url.search}`)}
            aria-label={`View batch job ${job.route} (${job.id})`}
          >
            View
          </a>
        </td>
      {/snippet}
    </QueryTable>
  </div>
{/if}

<style>
  .job-problem {
    margin-top: 1rem;
  }
  .filters {
    padding: var(--pad-card);
  }
  .filters :global(.form-field) {
    flex: 1 1 11rem;
  }
  .job-results {
    margin-top: 1.5rem;
  }
  .job-results :global(.scroll-table) {
    margin-top: 0;
  }
  td strong,
  td small {
    display: block;
  }
  .counts-cell span {
    margin-right: 0.45rem;
    white-space: nowrap;
  }
  .count-err {
    color: var(--danger);
    font-weight: 600;
  }
  .count-muted {
    color: var(--foreground-muted);
  }
</style>
