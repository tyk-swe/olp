<script lang="ts">
  import MediaJobDetail from './MediaJobDetail.svelte';
  import MediaJobList from './MediaJobList.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { confirmAction } from '#lib/components/confirm.js';
  import AsyncJobsPage from '#lib/components/AsyncJobsPage.svelte';
  import { mediaJobKeys } from '#lib/features/media/api.js';

  import { resolve } from '$app/paths';
  import { goto } from '$app/navigation';
  import { page } from '$app/state';
  import { useQueryClient } from '@tanstack/svelte-query';
  import {
    deleteMediaJob,
    downloadMediaJobContent,
    getMediaJob,
    listMediaJobs,
    refreshMediaJob,
    type MediaContentVariant
  } from '#lib/features/media/api.js';
  import { useJobPolling } from '#lib/listing/jobPolling.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import { downloadBlob } from '#lib/download.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    MEDIA_JOB_POLL_INTERVAL,
    mediaJobList,
    mediaJobPending,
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

  const polling = useJobPolling({
    jobId: () => jobId,
    filters,
    intervalMs: MEDIA_JOB_POLL_INTERVAL,
    isPending: mediaJobPending,
    listQueryKey: mediaJobKeys.page,
    listQueryFn: (applied, cursor, signal) => listMediaJobs({ ...applied, cursor }, signal),
    detailQueryKey: mediaJobKeys.detail,
    detailQueryFn: getMediaJob
  });

  async function refreshNow() {
    if (actionBusy) return;
    const targetJobId = jobId;
    await jobAction.run(
      () => refreshMediaJob(targetJobId),
      (updated) => {
        queryClient.setQueryData(mediaJobKeys.detail(targetJobId), updated);
        void queryClient.invalidateQueries({ queryKey: mediaJobKeys.pages() });
      },
      { key: 'refresh', failure: (error) => errorMessage(error, 'The refresh could not be completed.') }
    );
  }

  async function download() {
    if (actionBusy) return;
    const targetJobId = jobId;
    await jobAction.run(
      () => downloadMediaJobContent(targetJobId, downloadVariant),
      ({ blob, filename }) => {
        downloadBlob(blob, filename);
      },
      { key: 'download', failure: (error) => errorMessage(error, 'The content could not be downloaded.') }
    );
  }

  async function remove() {
    const job = polling.detail.data;
    if (!job || actionBusy) return;
    const targetJobId = jobId;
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
      () => deleteMediaJob(targetJobId, job.etag),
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

<AsyncJobsPage
  {jobId}
  title="Media jobs"
  detailTitle="Media job"
  back={{ href: resolve(`media-jobs${page.url.search}`), label: 'All media jobs' }}
  detailLoading="Loading media job…"
  detailFailure="The media job could not be loaded."
  {polling}
  {filters}
>
  {#snippet list(listProps)}
    <MediaJobList bind:listState {...listProps} />
  {/snippet}
  {#snippet detail(job)}
    <MediaJobDetail
      {job}
      {canOperate}
      {actionBusy}
      {actionError}
      bind:downloadVariant
      onDownload={download}
      onRefresh={refreshNow}
      onRemove={remove}
    />
  {/snippet}
</AsyncJobsPage>
