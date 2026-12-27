<script lang="ts" generics="Job">
  import type { Snippet } from 'svelte';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import LiveRefreshControl from '#lib/components/LiveRefreshControl.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import type { JobPollingController } from '#lib/listing/jobPolling.svelte.js';
  import { errorMessage, type CursorPage } from '#lib/management/http.js';

  type AsyncJobsListProps = {
    problem: string | null;
    blocked: boolean;
    query: CreateQueryResult<CursorPage<Job>>;
    onApply: (event: SubmitEvent) => void;
    onClear: () => void;
  };

  let {
    jobId = '',
    title,
    detailTitle,
    back,
    detailLoading,
    detailFailure,
    polling,
    filters,
    list,
    detail
  }: {
    jobId?: string;
    title: string;
    detailTitle: string;
    back: { href: string; label: string };
    detailLoading: string;
    detailFailure: string;
    polling: JobPollingController<Job>;
    filters: {
      readonly problem: string | null;
      readonly urlProblem: string | null;
      apply: (event?: SubmitEvent) => void;
      reset: () => void;
    };
    list: Snippet<[AsyncJobsListProps]>;
    detail: Snippet<[Job]>;
  } = $props();

  const listProps = $derived<AsyncJobsListProps>({
    problem: filters.problem,
    blocked: Boolean(filters.urlProblem),
    query: polling.jobs,
    onApply: filters.apply,
    onClear: filters.reset
  });
</script>

<PageTitle {title} />

{#if jobId}
  <PageHeader title={detailTitle} {back}>
    {#snippet actions()}
      {#key jobId}
        <LiveRefreshControl
          bind:paused={polling.paused}
          active={polling.detailPollingActive}
          intervalMs={polling.intervalMs}
          refreshing={polling.detail.isFetching}
          lastUpdatedAt={polling.detail.dataUpdatedAt}
          onRefresh={() => polling.detail.refetch({ throwOnError: true })}
        />
      {/key}
    {/snippet}
  </PageHeader>
  <QueryView query={polling.detail} loading={detailLoading} failure={errorMessage(polling.detail.error, detailFailure)}>
    {#if polling.detail.data}
      {@render detail(polling.detail.data)}
    {/if}
  </QueryView>
{:else}
  <PageHeader {title}>
    {#snippet actions()}
      <LiveRefreshControl
        bind:paused={polling.paused}
        active={polling.jobsPollingActive}
        intervalMs={polling.intervalMs}
        refreshing={polling.jobs.isFetching}
        refreshDisabled={Boolean(filters.urlProblem)}
        lastUpdatedAt={polling.jobs.dataUpdatedAt}
        onRefresh={() => polling.jobs.refetch({ throwOnError: true })}
      />
    {/snippet}
  </PageHeader>
  {@render list(listProps)}
{/if}
