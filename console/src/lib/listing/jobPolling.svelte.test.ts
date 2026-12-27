import { flushSync } from 'svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import { eventually } from '#test/eventually.js';
import { mountState } from '#test/mount.js';
import { jobPollInterval, useJobPolling } from './jobPolling.svelte.js';

type TestJob = { id: string; pending: boolean };
type TestQuery = { limit: number; route?: string };

describe('jobPollInterval', () => {
  it('returns intervalMs only when pending and not paused', () => {
    expect(jobPollInterval(true, false, 5_000)).toBe(5_000);
    expect(jobPollInterval(true, true, 5_000)).toBe(false);
    expect(jobPollInterval(false, false, 5_000)).toBe(false);
    expect(jobPollInterval(false, true, 5_000)).toBe(false);
  });
});

describe('useJobPolling', () => {
  it('pauses and resumes list polling and disables polling when urlProblem is set', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    onTestFinished(() => {
      vi.useRealTimers();
    });

    const listQueryFn = vi.fn(async () => ({ items: [{ id: 'job-1', pending: true }], nextCursor: null }));
    const detailQueryFn = vi.fn(async (id: string) => ({ id, pending: true }));

    const state = $state<{ jobId: string; urlProblem: string | null }>({ jobId: '', urlProblem: null });
    const filters = {
      applied: { limit: 25 } as TestQuery,
      cursor: undefined as string | undefined,
      get urlProblem() {
        return state.urlProblem;
      }
    };

    const { value: polling } = mountState(() =>
      useJobPolling<TestJob, TestQuery>({
        jobId: () => state.jobId,
        filters,
        intervalMs: 2_000,
        isPending: (job) => job.pending,
        listQueryKey: (applied, cursor) => ['test-jobs', 'page', applied, cursor ?? 'first'],
        listQueryFn,
        detailQueryKey: (id) => ['test-jobs', 'detail', id],
        detailQueryFn
      })
    );

    await eventually(() => {
      expect(listQueryFn).toHaveBeenCalledTimes(1);
      expect(polling.jobsPollingActive).toBe(true);
    });
    expect(detailQueryFn).not.toHaveBeenCalled();

    await vi.advanceTimersByTimeAsync(2_000);
    await eventually(() => expect(listQueryFn).toHaveBeenCalledTimes(2));

    polling.paused = true;
    flushSync();
    await vi.advanceTimersByTimeAsync(4_000);
    expect(listQueryFn).toHaveBeenCalledTimes(2);

    polling.paused = false;
    flushSync();
    await vi.advanceTimersByTimeAsync(2_000);
    await eventually(() => expect(listQueryFn).toHaveBeenCalledTimes(3));

    state.urlProblem = 'Invalid filter';
    flushSync();
    expect(polling.jobsPollingActive).toBe(false);
    await vi.advanceTimersByTimeAsync(4_000);
    expect(listQueryFn).toHaveBeenCalledTimes(3);
  });

  it('resets paused to false when jobId changes', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    onTestFinished(() => {
      vi.useRealTimers();
    });

    const listQueryFn = vi.fn(async () => ({ items: [] as TestJob[], nextCursor: null }));
    const detailQueryFn = vi.fn(async (id: string) => ({ id, pending: true }));

    const state = $state({ jobId: 'job-1' });
    const filters = { applied: { limit: 25 } as TestQuery, cursor: undefined, urlProblem: null };

    const { value: polling } = mountState(() =>
      useJobPolling<TestJob, TestQuery>({
        jobId: () => state.jobId,
        filters,
        intervalMs: 2_000,
        isPending: (job) => job.pending,
        listQueryKey: (applied, cursor) => ['test-jobs', 'page', applied, cursor ?? 'first'],
        listQueryFn,
        detailQueryKey: (id) => ['test-jobs', 'detail', id],
        detailQueryFn
      })
    );

    await eventually(() => {
      expect(detailQueryFn).toHaveBeenCalledWith('job-1', expect.any(AbortSignal));
      expect(polling.detailPollingActive).toBe(true);
    });

    polling.paused = true;
    flushSync();
    await vi.advanceTimersByTimeAsync(4_000);
    expect(detailQueryFn).toHaveBeenCalledTimes(1);

    state.jobId = 'job-2';
    flushSync();

    expect(polling.paused).toBe(false);
    await eventually(() => expect(detailQueryFn).toHaveBeenCalledWith('job-2', expect.any(AbortSignal)));

    await vi.advanceTimersByTimeAsync(2_000);
    await eventually(() => expect(detailQueryFn).toHaveBeenCalledTimes(3));
  });
});
