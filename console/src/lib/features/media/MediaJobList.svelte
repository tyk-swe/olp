<script lang="ts">
  import { page } from '$app/state';
  import { resolve } from '$app/paths';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { apiKeyOptions, providerOptions, routeSlugOptions } from '#lib/domain/options.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { timeInputType } from '#lib/listing/filters.js';
  import { errorMessage, type CursorPage } from '#lib/management/http.js';
  import { MEDIA_JOB_LIFECYCLES, MEDIA_JOB_STATES } from '#lib/management/enums.js';
  import { mediaJobSearch, mediaJobTone } from './mediaJobListState.js';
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
  <FormField label="Route">
    {#snippet control(attributes)}
      <EntityPicker {...attributes} source={routeSlugOptions} emptyLabel="All routes" bind:value={listState.route} />
    {/snippet}
  </FormField>
  <SelectField label="State" placeholder="All states" options={stateOptions} bind:value={listState.jobState} />
  <SelectField
    label="Lifecycle"
    placeholder="All lifecycles"
    options={lifecycleOptions}
    bind:value={listState.lifecycle}
  />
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
  <DateTimeField
    label="Created after"
    type={timeInputType(listState.createdAfter)}
    bind:value={listState.createdAfter}
  />
  <DateTimeField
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
      emptyText="Adjust your filters or submit a media generation request to see jobs here."
      emptyWhen={empty}
      filtering={Boolean(mediaJobSearch(listState.applied))}
      itemLabel={['media job', 'media jobs']}
      failure={errorMessage(query.error, 'Media jobs are unavailable.')}
      busy={query.isPlaceholderData}
      pages={empty ? undefined : { state: listState, next: query.data?.nextCursor, label: 'Media job pages' }}
    >
      {#snippet row(job)}
        <td>
          <strong>{job.route}</strong><small>
            {stateTitle(job.operation)}
          </small>
        </td>
        <td>
          {job.provider_name}<small>{job.provider_model}</small><small class="mono">
            {job.provider_id}
          </small>
        </td>
        <td>
          <StatusBadge label={stateTitle(job.state)} tone={mediaJobTone(job.state)} />
        </td>
        <td>{stateTitle(job.lifecycle)}</td>
        <td>
          {job.progress_percent == null ? '—' : `${job.progress_percent}%`}
        </td>
        <td>{formatDate(job.created_at)}</td>
        <td>{formatDate(job.updated_at)}</td>
        <td class="job-action">
          <a
            class="button button-secondary button-sm"
            href={resolve(`media-jobs/${job.id}${page.url.search}`)}
            aria-label={`View media job ${job.route} (${job.id})`}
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
</style>
