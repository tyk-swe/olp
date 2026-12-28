import { flushSync, getAllContexts, mount, unmount } from 'svelte';
import { beforeEach, describe, expect, it, onTestFinished, vi } from 'vitest';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { emptyCursorHistory } from '#lib/listing/pagination.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountState, mountWithState, setFieldValue } from '#test/mount.js';
import { mediaJobKeys, type MediaJob } from './api.js';
import { MEDIA_JOB_POLL_INTERVAL, mediaJobFilters, mediaJobList, type MediaJobListState } from './mediaJobListState.js';
import MediaJobsPage from './MediaJobsPage.svelte';
import MediaJobDetailRoute from '../../../routes/(console)/media-jobs/[jobId]/+page.svelte';

let currentUrl = $state(new URL('http://console.test/media-jobs'));
let currentParams = $state<{ jobId?: string }>({});

vi.mock('$app/state', () => ({
  page: {
    get url() {
      return currentUrl;
    },
    get params() {
      return currentParams;
    }
  }
}));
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
  currentUrl = new URL('http://console.test/media-jobs');
  currentParams = {};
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

    currentUrl = new URL('http://console.test/media-jobs?state=invalid_state');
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

  it('displays Gateway job ID and plain status-sync error copy on the media job detail view', async () => {
    serve(
      routes({
        'GET /api/v1/media-jobs/job-err': makeJob({
          id: 'job-err',
          state: 'failed',
          error_class: 'invalid_api_key',
          reconciliation_error: 'Provider rejected credentials.'
        }),
        'GET /api/v1/media-jobs/job-sync': makeJob({
          id: 'job-sync',
          state: 'failed',
          error_class: null,
          reconciliation_error: 'Upstream status endpoint timed out.'
        })
      }),
      ['read']
    );

    const props = $state({ jobId: 'job-err', listState: emptyListState() });
    const { target } = mountWithState(MediaJobsPage, props, { attach: true });

    await eventually(() => {
      expect(target.textContent).toContain('Gateway job ID');
      expect(target.textContent).toContain('Invalid API key');
      expect(target.textContent).toContain('Provider rejected credentials.');
    });
    expect(target.textContent).not.toContain('OLP job');
    expect(target.textContent).not.toContain('Reconciliation error');

    props.jobId = 'job-sync';
    flushSync();

    await eventually(() => {
      expect(target.textContent).toContain('Status sync error');
      expect(target.textContent).toContain('Upstream status endpoint timed out.');
    });
    expect(target.textContent).not.toContain('Reconciliation error');
  });

  it('scopes in-flight refreshNow cache writes to the captured targetJobId when jobId changes', async () => {
    const job1 = makeJob({ id: 'job-1', route: 'videos/one', state: 'succeeded', content_available: true });
    const job2 = makeJob({ id: 'job-2', route: 'videos/two', state: 'succeeded', content_available: true });

    let resolveRefresh!: (response: Response) => void;
    const refreshCalled = vi.fn();

    serve(
      (request) => {
        const url = new URL(request.url);
        if (request.method === 'GET' && url.pathname === '/api/v1/media-jobs/job-1') return json(job1);
        if (request.method === 'GET' && url.pathname === '/api/v1/media-jobs/job-2') return json(job2);
        if (request.method === 'POST' && url.pathname === '/api/v1/media-jobs/job-1/refresh') {
          refreshCalled();
          return new Promise<Response>((resolve) => {
            resolveRefresh = resolve;
          });
        }
        return json({ title: 'not found' }, 404);
      },
      ['read', 'configure']
    );

    const props = $state({ jobId: 'job-1', listState: emptyListState() });
    const { target, client } = mountWithState(MediaJobsPage, props, { attach: true });

    await eventually(() => expect(target.textContent).toContain('videos/one'));

    clickButton(target, 'Refresh now');
    await eventually(() => expect(refreshCalled).toHaveBeenCalledTimes(1));

    props.jobId = 'job-2';
    flushSync();
    await eventually(() => expect(target.textContent).toContain('videos/two'));

    resolveRefresh(json({ ...job1, progress_percent: 99 }));
    await eventually(() => {
      expect(client.getQueryData<MediaJob>(mediaJobKeys.detail('job-1'))?.progress_percent).toBe(99);
    });
    expect(client.getQueryData<MediaJob>(mediaJobKeys.detail('job-2'))?.id).toBe('job-2');
    expect(client.getQueryData<MediaJob>(mediaJobKeys.detail('job-2'))?.route).toBe('videos/two');
  });

  it('remounts media detail route on jobId change, resetting downloadVariant and actionError while preserving listState', async () => {
    const job1 = makeJob({ id: 'job-1', route: 'videos/first', state: 'succeeded', content_available: true });
    const job2 = makeJob({ id: 'job-2', route: 'videos/second', state: 'succeeded', content_available: true });

    serve(
      (request) => {
        const url = new URL(request.url);
        if (request.method === 'GET' && url.pathname === '/api/v1/media-jobs/job-1') return json(job1);
        if (request.method === 'GET' && url.pathname === '/api/v1/media-jobs/job-2') return json(job2);
        if (request.method === 'POST' && url.pathname === '/api/v1/media-jobs/job-1/refresh') {
          return problem(502, 'Media refresh failed upstream');
        }
        return json({ title: 'not found' }, 404);
      },
      ['read', 'configure']
    );

    currentUrl = new URL('http://console.test/media-jobs/job-1');
    currentParams = { jobId: 'job-1' };

    const { target, value } = mountState(
      ({ target }) => {
        mediaJobList.init(() => (currentParams.jobId ? `/${currentParams.jobId}` : ''));
        const sharedListState = mediaJobList.get();
        sharedListState.route = 'preserved-media-filter';
        const component = mount(MediaJobDetailRoute, { target, context: getAllContexts() });
        return { sharedListState, component };
      },
      { attach: true }
    );
    onTestFinished(() => unmount(value.component));

    await eventually(() => expect(target.textContent).toContain('videos/first'));

    const variantSelect = findControl(target, 'Variant', HTMLSelectElement);
    expect(variantSelect.value).toBe('video');
    setFieldValue(variantSelect, 'thumbnail');
    expect(variantSelect.value).toBe('thumbnail');

    clickButton(target, 'Refresh now');
    await eventually(() => expect(target.textContent).toContain('Media refresh failed upstream'));

    // Navigate to job-2 on the same dynamic route.
    currentUrl = new URL('http://console.test/media-jobs/job-2');
    currentParams = { jobId: 'job-2' };
    flushSync();

    await eventually(() => expect(target.textContent).toContain('videos/second'));
    expect(target.textContent).not.toContain('Media refresh failed upstream');
    expect(findControl(target, 'Variant', HTMLSelectElement).value).toBe('video');
    expect(value.sharedListState.route).toBe('preserved-media-filter');
  });
});
