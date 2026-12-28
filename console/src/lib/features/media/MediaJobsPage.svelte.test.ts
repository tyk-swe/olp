import { flushSync } from 'svelte';
import { beforeEach, describe, expect, it, onTestFinished, vi } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { emptyCursorHistory } from '#lib/listing/pagination.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import type { MediaJob } from './api.js';
import { MEDIA_JOB_POLL_INTERVAL, mediaJobFilters, type MediaJobListState } from './mediaJobListState.js';
import MediaJobsPage from './MediaJobsPage.svelte';

const mockPage = vi.hoisted(() => ({ url: new URL('http://console.test/media-jobs') }));

vi.mock('$app/state', () => ({ page: mockPage }));
vi.mock('$app/navigation', () => ({ goto: vi.fn() }));
vi.mock('#lib/components/confirm.js', () => ({ confirmAction: vi.fn() }));

function makeJob(overrides: Partial<MediaJob> = {}): MediaJob {
  return {
    id: 'job-1',
    api_key_id: 'key_1',
    content_available: false,
    etag: 'etag-1',
    surface: 'openai',
    route: 'videos/prod',
    operation: 'video',
    provider_id: 'prov_1',
    provider_name: 'OpenAI',
    provider_model: 'sora-2',
    state: 'running',
    lifecycle: 'active',
    progress_percent: 40,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:01:00Z',
    ...overrides
  };
}

function emptyListState(): MediaJobListState {
  const form = {
    route: '',
    jobState: '',
    lifecycle: '',
    apiKeyId: '',
    providerId: '',
    createdAfter: '',
    createdBefore: ''
  };
  return { ...emptyCursorHistory(), ...form, applied: mediaJobFilters(form) };
}

beforeEach(() => {
  mockPage.url = new URL('http://console.test/media-jobs');
});

describe('MediaJobsPage live refresh control', () => {
  it('pauses and resumes 3-second polling on the list view, keeps background polls silent, and preserves focus when pending jobs finish', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    onTestFinished(() => {
      vi.useRealTimers();
    });

    const listHandler = vi
      .fn()
      .mockReturnValueOnce({ items: [makeJob({ id: 'job-1', state: 'running' })] })
      .mockReturnValueOnce({ items: [makeJob({ id: 'job-1', state: 'running', progress_percent: 60 })] })
      .mockReturnValueOnce({ items: [makeJob({ id: 'job-1', state: 'running', progress_percent: 80 })] })
      .mockReturnValue({ items: [makeJob({ id: 'job-1', state: 'succeeded', progress_percent: 100 })] });

    serve(routes({ 'GET /api/v1/media-jobs': listHandler }), ['read']);

    const listState = $state(emptyListState());
    const { target } = mountWithState(MediaJobsPage, { listState }, { attach: true });

    await eventually(() => expect(listHandler).toHaveBeenCalledTimes(1));
    await eventually(() => expect(findButton(target, 'Pause updates')).toBeDefined());

    const liveRegion = () => target.querySelector('[role="status"]')!;
    expect(target.querySelector('.inline-status')?.textContent).toContain('Refreshes every 3 seconds.');
    expect(liveRegion().textContent).toBe('');

    // Background poll stays silent in role="status".
    await vi.advanceTimersByTimeAsync(MEDIA_JOB_POLL_INTERVAL);
    await eventually(() => expect(listHandler).toHaveBeenCalledTimes(2));
    expect(liveRegion().textContent).toBe('');

    // Pausing stops 3-second polling and announces pause.
    clickButton(target, 'Pause updates');
    expect(findButton(target, 'Resume updates')?.hasAttribute('aria-pressed')).toBe(false);
    expect(liveRegion().textContent).toBe('Live updates paused.');

    await vi.advanceTimersByTimeAsync(MEDIA_JOB_POLL_INTERVAL * 2);
    expect(listHandler).toHaveBeenCalledTimes(2);

    // Manual refresh works while paused and announces completion once.
    clickButton(target, 'Refresh');
    await eventually(() => {
      expect(listHandler).toHaveBeenCalledTimes(3);
      expect(liveRegion().textContent).toContain('Refreshed.');
    });

    // Resuming restarts 3-second polling; focus moves to Refresh if pause button was focused when pending jobs complete.
    clickButton(target, 'Resume updates');
    const pauseButton = findButton(target, 'Pause updates')!;
    const refreshButton = findButton(target, 'Refresh')!;
    pauseButton.focus();
    expect(document.activeElement).toBe(pauseButton);

    await vi.advanceTimersByTimeAsync(MEDIA_JOB_POLL_INTERVAL);
    await eventually(() => {
      expect(listHandler).toHaveBeenCalledTimes(4);
      expect(findButton(target, 'Pause updates')).toBeUndefined();
    });

    expect(document.activeElement).toBe(refreshButton);
    expect(target.querySelector('.inline-status')?.textContent).not.toContain('Refreshes every');
    expect(liveRegion()).not.toBeNull();

    await vi.advanceTimersByTimeAsync(MEDIA_JOB_POLL_INTERVAL * 2);
    expect(listHandler).toHaveBeenCalledTimes(4);
  });

  it('disables manual refresh and polling on the list view when urlProblem is set', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    onTestFinished(() => {
      vi.useRealTimers();
    });

    mockPage.url = new URL('http://console.test/media-jobs?state=invalid_state');
    const listHandler = vi.fn().mockReturnValue({ items: [makeJob()] });
    serve(routes({ 'GET /api/v1/media-jobs': listHandler }), ['read']);

    const listState = $state(emptyListState());
    const { target } = mountWithState(MediaJobsPage, { listState }, { attach: true });

    const refreshButton = findButton(target, 'Refresh')!;
    expect(refreshButton.disabled).toBe(true);
    expect(findButton(target, 'Pause updates')).toBeUndefined();

    await vi.advanceTimersByTimeAsync(MEDIA_JOB_POLL_INTERVAL * 2);
    expect(listHandler).not.toHaveBeenCalled();
  });

  it('pauses and resumes 3-second polling on the detail view and resets paused when jobId changes', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    onTestFinished(() => {
      vi.useRealTimers();
    });

    const job1Handler = vi
      .fn()
      .mockReturnValueOnce(makeJob({ id: 'job-1', state: 'running', progress_percent: 25 }))
      .mockReturnValue(makeJob({ id: 'job-1', state: 'running', progress_percent: 50 }));
    const job2Handler = vi
      .fn()
      .mockReturnValueOnce(makeJob({ id: 'job-2', state: 'queued', progress_percent: 0 }))
      .mockReturnValue(makeJob({ id: 'job-2', state: 'running', progress_percent: 15 }));

    serve(routes({ 'GET /api/v1/media-jobs/job-1': job1Handler, 'GET /api/v1/media-jobs/job-2': job2Handler }), [
      'read'
    ]);

    const props = $state({ jobId: 'job-1', listState: emptyListState() });
    const { target } = mountWithState(MediaJobsPage, props, { attach: true });

    await eventually(() => expect(job1Handler).toHaveBeenCalledTimes(1));
    await eventually(() => expect(findButton(target, 'Pause updates')).toBeDefined());

    const liveRegion = () => target.querySelector('[role="status"]')!;
    expect(liveRegion().textContent).toBe('');

    // Pause stops 3-second detail polling.
    clickButton(target, 'Pause updates');
    expect(findButton(target, 'Resume updates')?.hasAttribute('aria-pressed')).toBe(false);
    expect(liveRegion().textContent).toBe('Live updates paused.');

    await vi.advanceTimersByTimeAsync(MEDIA_JOB_POLL_INTERVAL * 2);
    expect(job1Handler).toHaveBeenCalledTimes(1);

    // Manual refresh works while paused.
    clickButton(target, 'Refresh');
    await eventually(() => {
      expect(job1Handler).toHaveBeenCalledTimes(2);
      expect(liveRegion().textContent).toContain('Refreshed.');
    });

    // Switching jobId resets paused to false and resumes 3-second polling for the new job.
    props.jobId = 'job-2';
    flushSync();

    await eventually(() => expect(job2Handler).toHaveBeenCalledTimes(1));
    await eventually(() => expect(findButton(target, 'Pause updates')?.hasAttribute('aria-pressed')).toBe(false));
    expect(liveRegion().textContent).toBe('');

    await vi.advanceTimersByTimeAsync(MEDIA_JOB_POLL_INTERVAL);
    await eventually(() => expect(job2Handler).toHaveBeenCalledTimes(2));
  });

  it('formats error classes and uses plain status-sync and Gateway job ID labels on the detail view', async () => {
    serve(
      routes({
        'GET /api/v1/media-jobs/job-err': makeJob({
          id: 'job-err',
          state: 'failed',
          error_class: 'upstream_unavailable',
          reconciliation_error: 'Provider returned 503.'
        }),
        'GET /api/v1/media-jobs/job-sync': makeJob({
          id: 'job-sync',
          state: 'failed',
          error_class: undefined,
          reconciliation_error: 'Timed out polling upstream status.'
        })
      }),
      ['read']
    );

    const props = $state({ jobId: 'job-err', listState: emptyListState() });
    const { target } = mountWithState(MediaJobsPage, props, { attach: true });

    await eventually(() => expect(target.textContent).toContain('Upstream provider unavailable'));
    expect(target.textContent).toContain('Gateway job ID');
    expect(target.textContent).toContain('job-err');
    expect(target.textContent).not.toContain('OLP job');
    expect(target.textContent).not.toContain('upstream_unavailable');

    props.jobId = 'job-sync';
    flushSync();

    await eventually(() => expect(target.textContent).toContain('Status sync error'));
    expect(target.textContent).not.toContain('Reconciliation error');
  });
});
