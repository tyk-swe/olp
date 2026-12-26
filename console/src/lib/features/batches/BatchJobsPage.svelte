<script lang="ts">
  import BatchJobDetail from './BatchJobDetail.svelte';
  import BatchJobList from './BatchJobList.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import LiveRefreshControl from '#lib/components/LiveRefreshControl.svelte';
  import { resolve } from '$app/paths';
  import { goto } from '$app/navigation';
  import { page } from '$app/state';
  import { applyListSearch } from '#lib/listing/urlSync.svelte.js';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import {
    batchJobKeys,
    cancelBatchJob,
    downloadBatchJobContent,
    getBatchJob,
    listBatchJobs,
    refreshBatchJob,
    retryBatchJobFailedLines,
    type BatchStreamKind
  } from '#lib/features/batches/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import { downloadBlob } from '#lib/download.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    BATCH_JOB_POLL_INTERVAL,
    batchJobFilters,
    batchJobPending,
    batchJobPollInterval,
    batchJobProblem,
    batchJobSearch,
    batchJobUrl,
    readBatchJobForm,
    type BatchJobListState
  } from '#lib/features/batches/batchJobListState.js';

  let { jobId = '', listState = $bindable() }: { jobId?: string; listState: BatchJobListState } = $props();

  let validation = $state<string | null>(null);
  const urlForm = $derived(readBatchJobForm(page.url.searchParams));
  const urlFilters = $derived(batchJobFilters(urlForm));
  const urlProblem = $derived(batchJobProblem());
  $effect(() => {
    void page.url.search;
    validation = null;
  });

  const queryClient = useQueryClient();
  const access = useRole();
  const canOperate = $derived(access.allows('POST /api/v1/batch-jobs/{job_id}/refresh'));
  const canDownload = $derived(access.allows('GET /api/v1/batch-jobs/{job_id}/content'));
  const canRetry = $derived(access.allows('POST /api/v1/batch-jobs/{job_id}/retry'));

  const jobAction = useAction();
  const actionBusy = $derived(jobAction.key || null);
  const actionError = $derived(jobAction.error || null);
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
    const applied = urlFilters;
    const cursor = batchJobSearch(applied) === batchJobSearch(listState.applied) ? listState.cursor : undefined;
    const isPaused = paused;
    return {
      queryKey: batchJobKeys.page(applied, cursor),
      queryFn: ({ signal }) => listBatchJobs({ ...applied, cursor }, signal),
      placeholderData: keepPreviousData,
      enabled: !jobId && !urlProblem,
      refetchInterval: isPaused
        ? false
        : (query) => batchJobPollInterval(query.state.data?.items.some(batchJobPending) ?? false, isPaused),
      refetchIntervalInBackground: false
    };
  });

  const detail = createQuery(() => {
    const isPaused = paused;
    return {
      queryKey: batchJobKeys.detail(jobId),
      queryFn: ({ signal }) => getBatchJob(jobId, signal),
      enabled: Boolean(jobId),
      refetchInterval: isPaused
        ? false
        : (query) => batchJobPollInterval(query.state.data != null && batchJobPending(query.state.data), isPaused),
      refetchIntervalInBackground: false
    };
  });

  const jobsPollingActive = $derived(!urlProblem && (jobs.data?.items.some(batchJobPending) ?? false));
  const detailPollingActive = $derived(detail.data != null && batchJobPending(detail.data));

  async function refreshNow() {
    if (actionBusy) return;
    await jobAction.run(
      () => refreshBatchJob(jobId),
      (updated) => {
        queryClient.setQueryData(batchJobKeys.detail(jobId), updated);
        void queryClient.invalidateQueries({ queryKey: batchJobKeys.pages() });
      },
      { key: 'refresh', failure: (error) => errorMessage(error, 'The batch status could not be refreshed.') }
    );
  }

  async function cancelJob() {
    if (actionBusy) return;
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
      () => cancelBatchJob(jobId),
      (updated) => {
        queryClient.setQueryData(batchJobKeys.detail(jobId), updated);
        void queryClient.invalidateQueries({ queryKey: batchJobKeys.pages() });
        notify('Cancellation requested at the upstream provider.');
      },
      { key: 'cancel', failure: (error) => errorMessage(error, 'The batch job could not be cancelled.') }
    );
  }

  async function retryFailed() {
    if (actionBusy) return;
    if (
      !(await confirmAction({
        title: 'Retry failed lines in a new batch job?',
        body: 'OLP will extract only the failed lines from the original input file, re-run input guardrails, and submit a linked retry batch.',
        confirmLabel: 'Retry failed lines'
      }))
    ) {
      return;
    }
    const idempotencyKey = crypto.randomUUID();
    await jobAction.run(
      () => retryBatchJobFailedLines(jobId, idempotencyKey),
      async (created, current) => {
        queryClient.setQueryData(batchJobKeys.detail(created.id), created);
        await queryClient.invalidateQueries({ queryKey: batchJobKeys.all });
        notify('Retry batch submitted.');
        if (!current()) return;
        await goto(resolve(`batch-jobs/${created.id}${page.url.search}`));
      },
      { key: 'retry', failure: (error) => errorMessage(error, 'Failed lines could not be retried.') }
    );
  }

  async function downloadStream(stream: BatchStreamKind) {
    if (actionBusy) return;
    await jobAction.run(
      () => downloadBatchJobContent(jobId, stream),
      ({ blob, filename }) => {
        downloadBlob(blob, filename);
      },
      {
        key: `download-${stream}`,
        failure: (error) => errorMessage(error, `The batch ${stream} JSONL could not be downloaded.`)
      }
    );
  }

  function apply(event: SubmitEvent) {
    event.preventDefault();
    validation = batchJobProblem();
    if (validation) return;
    applyListSearch(listState, batchJobUrl, batchJobSearch(batchJobFilters(listState)));
  }

  function clear() {
    validation = null;
    applyListSearch(listState, batchJobUrl, '');
  }
</script>

<PageTitle title="Batch jobs" />

{#if jobId}
  <PageHeader title="Batch job" back={{ href: resolve(`batch-jobs${page.url.search}`), label: 'All batch jobs' }}>
    {#snippet actions()}
      {#key jobId}
        <LiveRefreshControl
          bind:paused
          active={detailPollingActive}
          intervalMs={BATCH_JOB_POLL_INTERVAL}
          refreshing={detail.isFetching}
          lastUpdatedAt={detail.dataUpdatedAt}
          onRefresh={() => detail.refetch({ throwOnError: true })}
        />
      {/key}
    {/snippet}
  </PageHeader>
  <QueryView
    query={detail}
    loading="Loading batch job…"
    failure={errorMessage(detail.error, 'The batch job could not be loaded.')}
  >
    {#if detail.data}
      <BatchJobDetail
        job={detail.data}
        {canOperate}
        {canDownload}
        {canRetry}
        {actionBusy}
        {actionError}
        onRefresh={refreshNow}
        onCancel={cancelJob}
        onRetry={retryFailed}
        onDownload={downloadStream}
        onSettlementChanged={() => void detail.refetch()}
      />
    {/if}
  </QueryView>
{:else}
  <PageHeader title="Batch jobs">
    {#snippet actions()}
      <LiveRefreshControl
        bind:paused
        active={jobsPollingActive}
        intervalMs={BATCH_JOB_POLL_INTERVAL}
        refreshing={jobs.isFetching}
        refreshDisabled={Boolean(urlProblem)}
        lastUpdatedAt={jobs.dataUpdatedAt}
        onRefresh={() => jobs.refetch({ throwOnError: true })}
      />
    {/snippet}
  </PageHeader>
  <BatchJobList
    bind:listState
    problem={validation ?? urlProblem}
    blocked={Boolean(urlProblem)}
    query={jobs}
    onApply={apply}
    onClear={clear}
  />
{/if}
