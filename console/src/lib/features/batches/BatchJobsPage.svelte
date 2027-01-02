<script lang="ts">
  import BatchJobDetail from './BatchJobDetail.svelte';
  import BatchJobList from './BatchJobList.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import AsyncJobsPage from '#lib/components/AsyncJobsPage.svelte';
  import { resolve } from '$app/paths';
  import { goto } from '$app/navigation';
  import { page } from '$app/state';
  import { useQueryClient } from '@tanstack/svelte-query';
  import {
    batchJobKeys,
    batchSubmissionUnresolved,
    cancelBatchJob,
    downloadBatchJobContent,
    getBatchJob,
    listBatchJobs,
    refreshBatchJob,
    retryBatchJobFailedLines,
    type BatchStreamKind
  } from '#lib/features/batches/api.js';
  import { useJobPolling } from '#lib/listing/jobPolling.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import { downloadBlob } from '#lib/download.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    BATCH_JOB_POLL_INTERVAL,
    batchJobList,
    batchJobPending,
    type BatchJobListState
  } from '#lib/features/batches/batchJobListState.js';

  let { jobId = '', listState = $bindable() }: { jobId?: string; listState: BatchJobListState } = $props();

  const filters = batchJobList.useFilters(() => listState);

  const queryClient = useQueryClient();
  const access = useRole();
  const canOperate = $derived(access.allows('POST /api/v1/batch-jobs/{job_id}/refresh'));
  const canDownload = $derived(access.allows('GET /api/v1/batch-jobs/{job_id}/content'));
  const canRetry = $derived(access.allows('POST /api/v1/batch-jobs/{job_id}/retry'));

  const jobAction = useAction();
  const actionBusy = $derived(jobAction.key || null);
  const actionError = $derived(jobAction.error || null);

  $effect(() => {
    void jobId;
    jobAction.reset();
  });

  const polling = useJobPolling({
    jobId: () => jobId,
    filters,
    intervalMs: BATCH_JOB_POLL_INTERVAL,
    isPending: batchJobPending,
    listQueryKey: batchJobKeys.page,
    listQueryFn: (applied, cursor, signal) => listBatchJobs({ ...applied, cursor }, signal),
    detailQueryKey: batchJobKeys.detail,
    detailQueryFn: getBatchJob
  });

  async function refreshNow() {
    if (actionBusy) return;
    const targetJobId = jobId;
    await jobAction.run(
      () => refreshBatchJob(targetJobId),
      (updated) => {
        queryClient.setQueryData(batchJobKeys.detail(targetJobId), updated);
        void queryClient.invalidateQueries({ queryKey: batchJobKeys.pages() });
      },
      {
        key: 'refresh',
        failure: (error) =>
          jobId === targetJobId ? errorMessage(error, 'The batch status could not be refreshed.') : ''
      }
    );
  }

  async function cancelJob() {
    if (actionBusy) return;
    const targetJobId = jobId;
    if (
      !(await confirmAction({
        title: 'Cancel this batch job at the upstream provider?',
        body: 'Pending lines will stop processing. Completed lines may still incur provider usage charges.',
        confirmLabel: 'Cancel batch',
        danger: true
      }))
    ) {
      return;
    }
    await jobAction.run(
      () => cancelBatchJob(targetJobId),
      (updated) => {
        queryClient.setQueryData(batchJobKeys.detail(targetJobId), updated);
        void queryClient.invalidateQueries({ queryKey: batchJobKeys.pages() });
        notify('Cancellation requested at the upstream provider.');
      },
      {
        key: 'cancel',
        failure: (error) => (jobId === targetJobId ? errorMessage(error, 'The batch job could not be cancelled.') : '')
      }
    );
  }

  async function retryFailed() {
    if (actionBusy) return;
    const targetJobId = jobId;
    if (
      !(await confirmAction({
        title: 'Retry failed lines in a new batch job?',
        body: 'OLP will extract only the failed lines from the original input file, re-run input guardrails, and submit a linked retry batch.',
        confirmLabel: 'Retry failed lines'
      }))
    ) {
      return;
    }
    const accepted = await jobAction.run(
      () => retryBatchJobFailedLines(targetJobId),
      async (created, current) => {
        queryClient.setQueryData(batchJobKeys.detail(created.id), created);
        await queryClient.invalidateQueries({ queryKey: batchJobKeys.all });
        if (batchSubmissionUnresolved(created)) {
          notify('The retry outcome is still unknown. Check this job before retrying.', 'warning');
        } else {
          notify('Retry batch submitted.');
        }
        if (!current()) return;
        await goto(resolve(`batch-jobs/${created.id}${page.url.search}`));
      },
      {
        key: 'retry',
        failure: (error) => (jobId === targetJobId ? errorMessage(error, 'Failed lines could not be retried.') : '')
      }
    );
    // A lost or ambiguous response may still have linked a retry job to the parent.
    if (!accepted) await queryClient.invalidateQueries({ queryKey: batchJobKeys.detail(targetJobId) });
  }

  async function downloadStream(stream: BatchStreamKind) {
    if (actionBusy) return;
    const targetJobId = jobId;
    await jobAction.run(
      () => downloadBatchJobContent(targetJobId, stream),
      ({ blob, filename }) => {
        downloadBlob(blob, filename);
      },
      {
        key: `download-${stream}`,
        failure: (error) =>
          jobId === targetJobId ? errorMessage(error, `The batch ${stream} JSONL could not be downloaded.`) : ''
      }
    );
  }
</script>

<AsyncJobsPage
  {jobId}
  title="Batch jobs"
  detailTitle="Batch job"
  back={{ href: resolve(`batch-jobs${page.url.search}`), label: 'All batch jobs' }}
  detailLoading="Loading batch job…"
  detailFailure="The batch job could not be loaded."
  {polling}
  {filters}
>
  {#snippet list(listProps)}
    <BatchJobList bind:listState {...listProps} />
  {/snippet}
  {#snippet detail(job)}
    {#key job.id}
      <BatchJobDetail
        {job}
        {canOperate}
        {canDownload}
        {canRetry}
        {actionBusy}
        {actionError}
        onRefresh={refreshNow}
        onCancel={cancelJob}
        onRetry={retryFailed}
        onDownload={downloadStream}
        onSettlementChanged={() => void polling.detail.refetch()}
      />
    {/key}
  {/snippet}
</AsyncJobsPage>
