<script lang="ts">
  import { page } from '$app/state';
  import { resolve } from '$app/paths';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { timeInputType } from '#lib/listing/filters.js';
  import { errorMessage, type CursorPage } from '#lib/management/http.js';
  import { MEDIA_JOB_LIFECYCLES, MEDIA_JOB_STATES } from '#lib/management/enums.js';
  import { mediaJobTone } from './mediaJobListState.js';
  import type { MediaJob } from './api.js';
  import type { MediaJobListState } from './mediaJobListState.js';

  let {
    listState = $bindable(),
    problem,
    blocked,
    query,
    onApply,
    onClear
  }: {
    listState: MediaJobListState;
    problem: string | null;
    blocked: boolean;
    query: CreateQueryResult<CursorPage<MediaJob>>;
    onApply: (event: SubmitEvent) => void;
    onClear: () => void;
  } = $props();

  const items = $derived(query.data?.items ?? []);
  const empty = $derived(!query.isPlaceholderData && items.length === 0 && listState.history.length === 0);
  const stateOptions = $derived([
    ...(listState.jobState && !(MEDIA_JOB_STATES as readonly string[]).includes(listState.jobState)
      ? [{ value: listState.jobState, label: listState.jobState }]
      : []),
    ...MEDIA_JOB_STATES.map((value) => ({ value, label: stateTitle(value) }))
  ]);
  const lifecycleOptions = $derived([
    ...(listState.lifecycle && !(MEDIA_JOB_LIFECYCLES as readonly string[]).includes(listState.lifecycle)
      ? [{ value: listState.lifecycle, label: listState.lifecycle }]
      : []),
    ...MEDIA_JOB_LIFECYCLES.map((value) => ({ value, label: stateTitle(value) }))
  ]);
</script>

<form class="card filter-bar filters" aria-label="Media job filters" onsubmit={onApply}>
  <InputField label="Route" placeholder="All routes" bind:value={listState.route} />
  <SelectField label="State" placeholder="All states" options={stateOptions} bind:value={listState.jobState} />
  <SelectField
    label="Lifecycle"
    placeholder="All lifecycles"
    options={lifecycleOptions}
    bind:value={listState.lifecycle}
  />
  <InputField label="API key ID" class="mono" placeholder="All keys" bind:value={listState.apiKeyId} />
  <InputField label="Provider ID" class="mono" placeholder="All providers" bind:value={listState.providerId} />
  <InputField label="Created after" type={timeInputType(listState.createdAfter)} bind:value={listState.createdAfter} />
  <InputField
    label="Created before"
    type={timeInputType(listState.createdBefore)}
    bind:value={listState.createdBefore}
  />
  <FormActions submit="Apply filters" onCancel={onClear} cancelLabel="Clear" />
</form>
{#if problem}<div class="job-problem">
    <Callout tone="danger">{problem}</Callout>
  </div>{/if}
{#if !blocked}
  <div class="job-results">
    <div class="job-table-shell">
      <QueryTable
        {query}
        rows={items}
        key={(job) => job.id}
        label="Media job results"
        loading="Loading media jobs…"
        columns={[
          'Route / operation',
          'Provider',
          'State',
          'Lifecycle',
          'Progress',
          'Created',
          'Updated',
          { label: 'Actions', hidden: true }
        ]}
        caption="Asynchronous media jobs"
        emptyTitle="No matching media jobs"
        emptyText="No media jobs match these filters."
        emptyWhen={empty}
        failure={errorMessage(query.error, 'Media jobs are unavailable.')}
        busy={query.isPlaceholderData}
        pages={empty ? undefined : { state: listState, next: query.data?.nextCursor, label: 'Media job pages' }}
      >
        {#snippet row(job)}
          <td data-label="Route / operation">
            <strong>{job.route}</strong><small>
              {stateTitle(job.operation)}
            </small>
          </td>
          <td data-label="Provider">
            {job.provider_name}<small>{job.provider_model}</small><small class="mono">
              {job.provider_id}
            </small>
          </td>
          <td data-label="State">
            <StatusBadge label={stateTitle(job.state)} tone={mediaJobTone(job.state)} />
          </td>
          <td data-label="Lifecycle">{stateTitle(job.lifecycle)}</td>
          <td data-label="Progress">
            {job.progress_percent == null ? '—' : `${job.progress_percent}%`}
          </td>
          <td data-label="Created">{formatDate(job.created_at)}</td>
          <td data-label="Updated">{formatDate(job.updated_at)}</td>
          <td class="job-action">
            <a class="button button-secondary button-sm" href={resolve(`media-jobs/${job.id}${page.url.search}`)}>
              View
            </a>
          </td>
        {/snippet}
      </QueryTable>
    </div>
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
  td small {
    color: var(--foreground-muted);
  }
  @media (max-width: 40rem) {
    .job-table-shell :global(.table-shell) {
      overflow: visible;
      border: 0;
      background: transparent;
    }
    .job-table-shell :global(.data-table),
    .job-table-shell :global(.data-table tbody) {
      display: grid;
      gap: 0.75rem;
    }
    .job-table-shell :global(.data-table thead) {
      position: absolute;
      width: 1px;
      height: 1px;
      overflow: hidden;
      clip: rect(0, 0, 0, 0);
      white-space: nowrap;
    }
    .job-table-shell :global(.data-table tbody tr) {
      display: grid;
      grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
      gap: 0.75rem;
      padding: 1rem;
      border: 1px solid var(--border);
      border-radius: var(--radius-card);
      background: var(--surface);
    }
    .job-table-shell :global(.data-table tbody td) {
      display: block;
      min-width: 0;
      min-height: 0;
      padding: 0;
      border: 0;
      overflow-wrap: anywhere;
    }
    .job-table-shell :global(.data-table tbody td::before) {
      display: block;
      margin-bottom: 0.25rem;
      color: var(--foreground-muted);
      content: attr(data-label);
      font-size: var(--text-caption);
    }
    .job-table-shell :global(.table-shell .data-table tbody td:first-child) {
      position: static;
      max-width: none;
    }
    .job-table-shell :global(.data-table tbody td:first-child),
    .job-table-shell :global(.data-table tbody td.job-action) {
      grid-column: 1 / -1;
    }
    .job-table-shell :global(.data-table tbody td.job-action::before) {
      display: none;
    }
    .job-table-shell :global(.data-table tbody td.job-action .button) {
      width: 100%;
    }
  }
</style>
