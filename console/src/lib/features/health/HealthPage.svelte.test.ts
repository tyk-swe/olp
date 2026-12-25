import { expect, it, onTestFinished, vi } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import { HEALTH_POLL_INTERVAL } from './api.js';
import HealthPage from './HealthPage.svelte';

function readFacts(target: ParentNode) {
  return (label: string) =>
    [...target.querySelectorAll('dt')]
      .find((term) => term.textContent?.trim() === label)
      ?.nextElementSibling?.textContent?.trim() ?? '';
}

const healthyPayload = {
  status: 'ok',
  generation: 1,
  asynchronous_plane: 'healthy',
  asynchronous_plane_current: true,
  asynchronous_plane_drained: true,
  worker_tasks_stale: 0,
  worker_tasks_unknown: 0,
  media_reconciliation_pending: 0,
  request_metadata_gateway_unresolved_epochs: 0,
  request_metadata_consumer_pending_events: 0
};

it.each([
  { stale: null, reported: 'Unknown', checkpoints: 'Unknown', progress: 'Unknown' },
  { stale: 0, reported: '0', checkpoints: 'Unknown', progress: 'No progress recorded' },
  { stale: 1, reported: '1', checkpoints: 'Behind', progress: 'No progress recorded' }
])('reports missing diagnostics with $stale stale tasks', async (scenario) => {
  const { stale, reported, checkpoints, progress } = scenario;
  serve(
    routes({
      '/api/v1/health/ready': {
        status: 'degraded',
        asynchronous_plane: 'unknown',
        asynchronous_plane_current: false,
        asynchronous_plane_drained: false,
        worker_tasks_stale: stale,
        worker_tasks_unknown: stale == null ? null : 0,
        media_reconciliation_pending: 0,
        request_metadata_gateway_unresolved_epochs: null,
        request_metadata_consumer_pending_events: null
      }
    }),
    ['read']
  );
  const { target } = mountWithState(HealthPage, undefined, { attach: true });
  const value = readFacts(target);

  await eventually(() => expect(value('Stale task checkpoints')).toBe(reported));
  expect(value('Checkpoints')).toBe(checkpoints);
  expect(value('Last progress')).toBe(progress);
  expect(value('Queues')).toBe('Unknown');
  expect(value('Worker checkpoint')).toBe('Unknown');
  expect(value('Unreviewed gateway restarts')).toBe('Unknown');
  expect(value('Pending acknowledgements')).toBe('Unknown');
  expect(value('Pending')).toBe('0');
});

it('pauses and resumes all five health queries and keeps background polls silent in role="status"', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  onTestFinished(() => {
    vi.useRealTimers();
  });

  const readiness = vi.fn().mockReturnValue(healthyPayload);
  const providers = vi.fn().mockReturnValue({ window_minutes: 15, items: [] });
  const persistence = vi
    .fn()
    .mockReturnValue({
      complete: true,
      window_start: '2026-01-01T00:00:00Z',
      window_end: '2026-01-02T00:00:00Z',
      missing_buckets: 0
    });
  const generations = vi.fn().mockReturnValue({ items: [] });
  const epochs = vi.fn().mockReturnValue({ items: [] });

  serve(
    routes({
      'GET /api/v1/health/ready': readiness,
      'GET /api/v1/provider-health': providers,
      'GET /api/v1/usage/completeness': persistence,
      'GET /api/v1/runtime-generations': generations,
      'GET /api/v1/request-metadata/gateway-epochs': epochs
    }),
    ['read', 'usage']
  );

  const { target } = mountWithState(HealthPage, undefined, { attach: true });

  await eventually(() => {
    expect(readiness).toHaveBeenCalledTimes(1);
    expect(providers).toHaveBeenCalledTimes(1);
    expect(persistence).toHaveBeenCalledTimes(1);
    expect(generations).toHaveBeenCalledTimes(1);
    expect(epochs).toHaveBeenCalledTimes(1);
  });

  const liveRegion = target.querySelector('[role="status"]')!;
  expect(liveRegion.textContent).toBe('');

  // Background poll cycle updates queries without mutating role="status".
  await vi.advanceTimersByTimeAsync(HEALTH_POLL_INTERVAL);
  await eventually(() => {
    expect(readiness).toHaveBeenCalledTimes(2);
    expect(providers).toHaveBeenCalledTimes(2);
    expect(persistence).toHaveBeenCalledTimes(2);
    expect(generations).toHaveBeenCalledTimes(2);
    expect(epochs).toHaveBeenCalledTimes(2);
  });
  expect(liveRegion.textContent).toBe('');

  // Pausing stops all five polling timers and announces once.
  clickButton(target, 'Pause updates');
  const resumeButton = findButton(target, 'Resume updates');
  expect(resumeButton).toBeDefined();
  expect(resumeButton?.hasAttribute('aria-pressed')).toBe(false);
  expect(liveRegion.textContent).toBe('Live updates paused.');

  await vi.advanceTimersByTimeAsync(HEALTH_POLL_INTERVAL * 2);
  expect(readiness).toHaveBeenCalledTimes(2);
  expect(providers).toHaveBeenCalledTimes(2);
  expect(persistence).toHaveBeenCalledTimes(2);
  expect(generations).toHaveBeenCalledTimes(2);
  expect(epochs).toHaveBeenCalledTimes(2);

  // Manual refresh works while paused and announces completion.
  clickButton(target, 'Refresh');
  await eventually(() => {
    expect(readiness).toHaveBeenCalledTimes(3);
    expect(providers).toHaveBeenCalledTimes(3);
    expect(persistence).toHaveBeenCalledTimes(3);
    expect(generations).toHaveBeenCalledTimes(3);
    expect(epochs).toHaveBeenCalledTimes(3);
    expect(liveRegion.textContent).toContain('Refreshed.');
  });

  // Resuming restarts 15-second polling and announces once.
  clickButton(target, 'Resume updates');
  const pauseButton = findButton(target, 'Pause updates');
  expect(pauseButton).toBeDefined();
  expect(pauseButton?.hasAttribute('aria-pressed')).toBe(false);
  expect(liveRegion.textContent).toBe('Live updates resumed.');

  await vi.advanceTimersByTimeAsync(HEALTH_POLL_INTERVAL);
  await eventually(() => {
    expect(readiness).toHaveBeenCalledTimes(4);
    expect(providers).toHaveBeenCalledTimes(4);
    expect(persistence).toHaveBeenCalledTimes(4);
    expect(generations).toHaveBeenCalledTimes(4);
    expect(epochs).toHaveBeenCalledTimes(4);
  });
});
