<script lang="ts">
  import { page } from '$app/state';
  import { resolve } from '$app/paths';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import AsyncJobList from '#lib/components/AsyncJobList.svelte';
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import EntityLink from '#lib/components/EntityLink.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { stateTitle } from '#lib/format.js';
  import { filterOptions, timeInputType } from '#lib/listing/filters.js';
  import type { CursorPage } from '#lib/management/http.js';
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

  const lifecycleOptions = $derived(filterOptions(MEDIA_JOB_LIFECYCLES, listState.lifecycle, stateTitle));
</script>

<AsyncJobList
  bind:listState
  states={MEDIA_JOB_STATES}
  filtersLabel="Media job filters"
  {problem}
  {blocked}
  {query}
  {onApply}
  {onClear}
  resultsLabel="Media job results"
  loading="Loading media jobs…"
  columns={['Route / operation', 'Provider', 'State', 'Lifecycle', 'Progress']}
  caption="Asynchronous media jobs"
  emptyTitle="No matching media jobs"
  emptyText="Adjust your filters or submit a media generation request to see jobs here."
  filtering={Boolean(mediaJobSearch(listState.applied))}
  itemLabel={['media job', 'media jobs']}
  failureMessage="Media jobs are unavailable."
  pagesLabel="Media job pages"
  detailHref={(job) => resolve(`media-jobs/${job.id}${page.url.search}`)}
  viewLabel={(job) => `View media job ${job.route} (${job.id})`}
>
  {#snippet afterStateFilters()}
    <SelectField
      label="Lifecycle"
      placeholder="All lifecycles"
      options={lifecycleOptions}
      bind:value={listState.lifecycle}
    />
  {/snippet}
  {#snippet trailingFilters()}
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
  {/snippet}
  {#snippet row(job)}
    <td>
      <strong>{job.route}</strong><small>
        {stateTitle(job.operation)}
      </small>
    </td>
    <td>
      <EntityLink
        kind="provider"
        id={job.provider_id}
        label={job.provider_name || job.provider_id}
        mono={!job.provider_name}
      />
      <small>{job.provider_model}</small>
    </td>
    <td>
      <StatusBadge label={stateTitle(job.state)} tone={mediaJobTone(job.state)} />
    </td>
    <td>{stateTitle(job.lifecycle)}</td>
    <td>
      {job.progress_percent == null ? '—' : `${job.progress_percent}%`}
    </td>
  {/snippet}
</AsyncJobList>
