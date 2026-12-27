import { createQuery, keepPreviousData, type CreateQueryResult } from '@tanstack/svelte-query';
import type { CursorPage } from '#lib/management/http.js';

export type JobPollingFilters<Query> = {
  readonly applied: Query;
  readonly cursor: string | undefined;
  readonly urlProblem: string | null;
};

export type JobPollingOptions<Job, Query> = {
  jobId: () => string;
  filters: JobPollingFilters<Query>;
  intervalMs: number;
  isPending: (job: Job) => boolean;
  listQueryKey: (applied: Query, cursor: string | undefined) => readonly unknown[];
  listQueryFn: (applied: Query, cursor: string | undefined, signal: AbortSignal) => Promise<CursorPage<Job>>;
  detailQueryKey: (jobId: string) => readonly unknown[];
  detailQueryFn: (jobId: string, signal: AbortSignal) => Promise<Job>;
};

export type JobPollingController<Job> = {
  paused: boolean;
  readonly intervalMs: number;
  readonly jobs: CreateQueryResult<CursorPage<Job>>;
  readonly detail: CreateQueryResult<Job>;
  readonly jobsPollingActive: boolean;
  readonly detailPollingActive: boolean;
};

// TanStack Query already skips interval fetches while the page is in the
// background. Returning false for a hidden tab would clear the interval, and
// nothing re-evaluates it when the tab becomes visible again.
export function jobPollInterval(pending: boolean, paused: boolean, intervalMs: number): number | false {
  return pending && !paused ? intervalMs : false;
}

export function useJobPolling<Job, Query>(options: JobPollingOptions<Job, Query>): JobPollingController<Job> {
  let paused = $state(false);
  let previousJobId: string | undefined;

  $effect(() => {
    const currentJobId = options.jobId();
    if (previousJobId !== undefined && previousJobId !== currentJobId) {
      paused = false;
    }
    previousJobId = currentJobId;
  });

  const jobs = createQuery(() => {
    const { applied, cursor, urlProblem } = options.filters;
    const isPaused = paused;
    const currentJobId = options.jobId();
    return {
      queryKey: options.listQueryKey(applied, cursor),
      queryFn: ({ signal }) => options.listQueryFn(applied, cursor, signal),
      placeholderData: keepPreviousData,
      enabled: !currentJobId && !urlProblem,
      refetchInterval: isPaused
        ? false
        : (query) =>
            jobPollInterval(query.state.data?.items.some(options.isPending) ?? false, isPaused, options.intervalMs),
      refetchIntervalInBackground: false
    };
  });

  const detail = createQuery(() => {
    const isPaused = paused;
    const currentJobId = options.jobId();
    return {
      queryKey: options.detailQueryKey(currentJobId),
      queryFn: ({ signal }) => options.detailQueryFn(currentJobId, signal),
      enabled: Boolean(currentJobId),
      refetchInterval: isPaused
        ? false
        : (query) =>
            jobPollInterval(
              query.state.data != null && options.isPending(query.state.data),
              isPaused,
              options.intervalMs
            ),
      refetchIntervalInBackground: false
    };
  });

  const jobsPollingActive = $derived(
    !options.filters.urlProblem && (jobs.data?.items.some(options.isPending) ?? false)
  );
  const detailPollingActive = $derived(detail.data != null && options.isPending(detail.data));

  return {
    get paused() {
      return paused;
    },
    set paused(value: boolean) {
      paused = value;
    },
    intervalMs: options.intervalMs,
    jobs,
    detail,
    get jobsPollingActive() {
      return jobsPollingActive;
    },
    get detailPollingActive() {
      return detailPollingActive;
    }
  };
}
