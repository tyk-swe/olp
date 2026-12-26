<script lang="ts">
  import MediaJobDetail from './MediaJobDetail.svelte';
  import MediaJobList from './MediaJobList.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import LiveRefreshControl from '#lib/components/LiveRefreshControl.svelte';
  import { mediaJobKeys } from '#lib/features/media/api.js';

  import { resolve } from '$app/paths';
  import { goto } from '$app/navigation';
  import { page } from '$app/state';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import {
    deleteMediaJob,
    downloadMediaJobContent,
    getMediaJob,
    listMediaJobs,
    refreshMediaJob,
    type MediaContentVariant
  } from '#lib/features/media/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import { downloadBlob } from '#lib/download.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    MEDIA_JOB_POLL_INTERVAL,
    mediaJobList,
    mediaJobPending,
    mediaJobPollInterval,
    type MediaJobListState
  } from '#lib/features/media/mediaJobListState.js';

  let { jobId = '', listState = $bindable() }: { jobId?: string; listState: MediaJobListState } = $props();

  const filters = mediaJobList.useFilters(() => listState);
  const queryClient = useQueryClient();
  const access = useRole();
  const canOperate = $derived(access.allows('DELETE /api/v1/media-jobs/{job_id}'));

  const jobAction = useAction();
  const actionBusy = $derived(jobAction.key || null);
  const actionError = $derived(jobAction.error || null);
  let downloadVariant = $state<MediaContentVariant>('video');
  let paused = $state(false);
  let previousJobId: string | undefined;

  $effect(() => {
    const currentJobId = jobId;
    if (previousJobId !== undefined && previousJobId !== currentJobId) {
      paused = false;
    }
    previousJobId = currentJobId;
  });

  const jobs = createQuery(() => {
    const { applied, cursor } = filters;
    const isPaused = paused;
    return {
      queryKey: mediaJobKeys.page(applied, cursor),
      queryFn: ({ signal }) => listMediaJobs({ ...applied, cursor }, signal),
      placeholderData: keepPreviousData,
      enabled: !jobId && !filters.urlProblem,
      refetchInterval: isPaused
        ? false
        : (query) => mediaJobPollInterval(query.state.data?.items.some(mediaJobPending) ?? false, isPaused),
      refetchIntervalInBackground: false
    };
  });
  const detail = createQuery(() => {
    const isPaused = paused;
    return {
      queryKey: mediaJobKeys.detail(jobId),
      queryFn: ({ signal }) => getMediaJob(jobId, signal),
      enabled: Boolean(jobId),
      refetchInterval: isPaused
        ? false
        : (query) => mediaJobPollInterval(query.state.data != null && mediaJobPending(query.state.data), isPaused),
      refetchIntervalInBackground: false
    };
  });
  const jobsPollingActive = $derived(!filters.urlProblem && (jobs.data?.items.some(mediaJobPending) ?? false));
  const detailPollingActive = $derived(detail.data != null && mediaJobPending(detail.data));

  async function refreshNow() {
    if (actionBusy) return;
    await jobAction.run(
      () => refreshMediaJob(jobId),
      (updated) => {
        queryClient.setQueryData(mediaJobKeys.detail(jobId), updated);
        void queryClient.invalidateQueries({ queryKey: mediaJobKeys.pages() });
      },
      { key: 'refresh', failure: (error) => errorMessage(error, 'The refresh could not be completed.') }
    );
  }

  async function download() {
    if (actionBusy) return;
    await jobAction.run(
      () => downloadMediaJobContent(jobId, downloadVariant),
      ({ blob, filename }) => {
        downloadBlob(blob, filename);
      },
      { key: 'download', failure: (error) => errorMessage(error, 'The content could not be downloaded.') }
    );
  }

  async function remove() {
    const job = detail.data;
    if (!job || actionBusy) return;
    if (
      !(await confirmAction({
        title: 'Delete the provider’s copy of this output?',
        body: 'This only removes the file stored at the provider. It doesn’t cancel the job.',
        confirmLabel: 'Delete output',
        danger: true
      }))
    )
      return;
    await jobAction.run(
      () => deleteMediaJob(jobId, job.etag),
      async (_, current) => {
        await queryClient.invalidateQueries({ queryKey: mediaJobKeys.all });
        if (!current()) return;
        await goto(resolve(`media-jobs${page.url.search}`));
      },
      {
        key: 'delete',
        failure: (error) => {
          // A refused delete may still have moved the job (for example to
          // delete_pending with a new ETag), so show the server's current
          // state.
          void queryClient.invalidateQueries({ queryKey: mediaJobKeys.all });
          return errorMessage(error, 'The job could not be deleted.');
        }
      }
    );
  }
</script>

<PageTitle title="Media jobs" />

{#if jobId}
  <PageHeader title="Media job" back={{ href: resolve(`media-jobs${page.url.search}`), label: 'All media jobs' }}>
    {#snippet actions()}
      {#key jobId}
        <LiveRefreshControl
          bind:paused
          active={detailPollingActive}
          intervalMs={MEDIA_JOB_POLL_INTERVAL}
          refreshing={detail.isFetching}
          lastUpdatedAt={detail.dataUpdatedAt}
          onRefresh={() => detail.refetch({ throwOnError: true })}
        />
      {/key}
    {/snippet}
  </PageHeader>
  <QueryView
    query={detail}
    loading="Loading media job…"
    failure={errorMessage(detail.error, 'The media job could not be loaded.')}
  >
    {#if detail.data}
      <MediaJobDetail
        job={detail.data}
        {canOperate}
        {actionBusy}
        {actionError}
        bind:downloadVariant
        onDownload={download}
        onRefresh={refreshNow}
        onRemove={remove}
      />
    {/if}
  </QueryView>
{:else}
  <PageHeader title="Media jobs">
    {#snippet actions()}
      <LiveRefreshControl
        bind:paused
        active={jobsPollingActive}
        intervalMs={MEDIA_JOB_POLL_INTERVAL}
        refreshing={jobs.isFetching}
        refreshDisabled={Boolean(filters.urlProblem)}
        lastUpdatedAt={jobs.dataUpdatedAt}
        onRefresh={() => jobs.refetch({ throwOnError: true })}
      />
    {/snippet}
  </PageHeader>
  <MediaJobList
    bind:listState
    problem={filters.problem}
    blocked={Boolean(filters.urlProblem)}
    query={jobs}
    onApply={filters.apply}
    onClear={filters.reset}
  />
{/if}
