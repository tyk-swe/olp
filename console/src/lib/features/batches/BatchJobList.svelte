<script lang="ts">
  import { page } from '$app/state';
  import { resolve } from '$app/paths';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import AsyncJobList from '#lib/components/AsyncJobList.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { stateTitle } from '#lib/format.js';
  import type { CursorPage } from '#lib/management/http.js';
  import { BATCH_JOB_STATES, batchJobSearch, batchJobTone } from './batchJobListState.js';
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

  const filtering = $derived(Boolean(batchJobSearch(listState.applied)));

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

<AsyncJobList
  bind:listState
  states={BATCH_JOB_STATES}
  filtersLabel="Batch job filters"
  {problem}
  {blocked}
  {query}
  {onApply}
  {onClear}
  resultsLabel="Batch job results"
  loading="Loading batch jobs…"
  columns={['Route / operation', 'Provider', 'State', 'Item counts', 'Guardrails']}
  caption="Asynchronous batch jobs"
  emptyTitle={filtering ? 'No matching batch jobs' : 'No batch jobs yet'}
  emptyText={filtering
    ? 'Adjust or clear your filters to view other batch jobs.'
    : 'Submit a batch request through the gateway to monitor jobs here.'}
  {filtering}
  itemLabel={['batch job', 'batch jobs']}
  failureMessage="Batch jobs are unavailable."
  pagesLabel="Batch job pages"
  detailHref={(job) => resolve(`batch-jobs/${job.id}${page.url.search}`)}
  viewLabel={(job) => `View batch job ${job.route} (${job.id})`}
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
  {/snippet}
</AsyncJobList>

<style>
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
