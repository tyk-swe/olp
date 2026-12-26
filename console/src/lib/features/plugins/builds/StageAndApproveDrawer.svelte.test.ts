import { flushSync } from 'svelte';
import { expect, it, onTestFinished, vi } from 'vitest';
import type { Build } from '#lib/domain/plugins/api.js';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import StageAndApproveDrawer from './StageAndApproveDrawer.svelte';
import { STAGE_POLL_INTERVAL } from './api.js';

const manifest = {
  name: 'fixture',
  version: '2',
  source: 'npm:fixture@2',
  pi: false,
  package_digest: 'a'.repeat(64),
  runtime_digest: 'b'.repeat(64),
  providers: ['sample'],
  permissions: { origins: ['https://example.test'], files: [], executables: [] }
};

const build: Build = {
  id: 'build-1',
  bundle_digest: 'c'.repeat(64),
  etag: 'original',
  egress_mode: 'allowlist',
  allowed_origins: ['https://example.test'],
  digest: 'f'.repeat(64),
  approved_at: '2026-01-01T00:00:00Z',
  approved_by: 'owner',
  revoked_at: null,
  manifest
};

const communityInput = { kind: 'community' as const, name: 'Cloud', source: 'community:@sample/provider-cloud' };

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((res) => {
    resolve = res;
  });
  return { promise, resolve };
}

it('pauses and resumes polling, preserves logs with manual refresh, and hides pause when ready', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  onTestFinished(() => {
    vi.useRealTimers();
  });

  const poll = vi
    .fn()
    .mockReturnValueOnce({ status: 'staging', source: communityInput.source, logs: 'step 1: downloading' })
    .mockReturnValueOnce({ status: 'staging', source: communityInput.source, logs: 'step 2: bundling' })
    .mockReturnValue({
      status: 'ready',
      source: communityInput.source,
      logs: 'step 3: ready',
      manifest,
      bundle_digest: build.bundle_digest,
      suggested_origins: [{ origin: 'https://example.test', confidence: 'high', reason: 'Provider API' }]
    });

  serve(
    routes({
      'POST /api/v1/code/plugin-stage-jobs': { id: 'stage-1' },
      'GET /api/v1/code/plugin-stage-jobs/stage-1': poll,
      'GET /api/v1/code/plugin-builds': { items: [] }
    }),
    ['manage_plugins', 'read']
  );

  const { target } = mountWithState(
    StageAndApproveDrawer,
    { input: communityInput, maxBytes: 1024, onClose: vi.fn(), onApproved: vi.fn() },
    { attach: true }
  );

  await eventually(() => expect(target.textContent).toContain('step 1: downloading'));
  expect(poll).toHaveBeenCalledTimes(1);

  const liveRegion = () => target.querySelector('.live-refresh [role="status"]')!;
  expect(liveRegion().textContent).toBe('');

  // Pause stops 1-second polling while preserving existing logs.
  clickButton(target, 'Pause updates');
  expect(findButton(target, 'Resume updates')).toBeDefined();
  expect(liveRegion().textContent).toBe('Live updates paused.');
  expect(target.textContent).toContain('step 1: downloading');

  await vi.advanceTimersByTimeAsync(STAGE_POLL_INTERVAL * 3);
  expect(poll).toHaveBeenCalledTimes(1);
  expect(target.textContent).toContain('step 1: downloading');

  // Manual refresh fetches updated logs while staying paused.
  clickButton(target, 'Refresh status');
  await eventually(() => {
    expect(poll).toHaveBeenCalledTimes(2);
    expect(target.textContent).toContain('step 2: bundling');
    expect(liveRegion().textContent).toContain('Refreshed.');
  });

  await vi.advanceTimersByTimeAsync(STAGE_POLL_INTERVAL * 2);
  expect(poll).toHaveBeenCalledTimes(2);

  // Resume restarts 1-second polling and hides pause control once staging reaches ready.
  clickButton(target, 'Resume updates');
  expect(findButton(target, 'Pause updates')).toBeDefined();
  expect(liveRegion().textContent).toBe('Live updates resumed.');

  await vi.advanceTimersByTimeAsync(STAGE_POLL_INTERVAL);
  await eventually(() => {
    expect(poll).toHaveBeenCalledTimes(3);
    expect(findButton(target, 'Approve installation')).toBeDefined();
  });
  expect(findButton(target, 'Pause updates')).toBeUndefined();
  expect(findButton(target, 'Resume updates')).toBeUndefined();
});

it('hides the pause button and moves focus to Refresh status when staging fails', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  onTestFinished(() => {
    vi.useRealTimers();
  });

  const poll = vi
    .fn()
    .mockReturnValueOnce({ status: 'staging', source: communityInput.source, logs: 'running' })
    .mockReturnValue({
      status: 'failed',
      source: communityInput.source,
      logs: 'error output',
      error_detail: 'Build failed'
    });

  serve(
    routes({
      'POST /api/v1/code/plugin-stage-jobs': { id: 'stage-fail' },
      'GET /api/v1/code/plugin-stage-jobs/stage-fail': poll
    }),
    ['manage_plugins', 'read']
  );

  const { target } = mountWithState(
    StageAndApproveDrawer,
    { input: communityInput, maxBytes: 1024, onClose: vi.fn(), onApproved: vi.fn() },
    { attach: true }
  );

  await eventually(() => expect(findButton(target, 'Pause updates')).toBeDefined());
  const pauseButton = findButton(target, 'Pause updates')!;
  pauseButton.focus();
  expect(document.activeElement).toBe(pauseButton);

  await vi.advanceTimersByTimeAsync(STAGE_POLL_INTERVAL);
  await eventually(() => expect(target.textContent).toContain('Build failed'));

  expect(findButton(target, 'Pause updates')).toBeUndefined();
  const refreshButton = findButton(target, 'Refresh status');
  expect(refreshButton).toBeDefined();
  expect(document.activeElement).toBe(refreshButton);
});

it('allows closing the drawer during polling via Close button or Escape and resets paused state', async () => {
  const onClose = vi.fn();
  serve(
    routes({
      'POST /api/v1/code/plugin-stage-jobs': { id: 'stage-close' },
      'GET /api/v1/code/plugin-stage-jobs/stage-close': {
        status: 'staging',
        source: communityInput.source,
        logs: 'staging in progress'
      }
    }),
    ['manage_plugins', 'read']
  );

  const { target } = mountWithState(
    StageAndApproveDrawer,
    { input: communityInput, maxBytes: 1024, onClose, onApproved: vi.fn() },
    { attach: true }
  );

  await eventually(() => expect(target.textContent).toContain('staging in progress'));

  const closeButton = target.querySelector<HTMLButtonElement>('button[aria-label="Close"]');
  expect(closeButton?.disabled).toBe(false);

  const cancel = new Event('cancel', { cancelable: true });
  target.querySelector('dialog')?.dispatchEvent(cancel);
  expect(cancel.defaultPrevented).toBe(false);

  clickButton(target, 'Pause updates');
  expect(findButton(target, 'Resume updates')).toBeDefined();

  closeButton?.click();
  flushSync();

  expect(onClose).toHaveBeenCalledOnce();
  expect(findButton(target, 'Pause updates')).toBeDefined();
});

it('blocks closing while startStage or approveStage requests are in flight', async () => {
  const startRequest = deferred<{ id: string }>();
  const approveRequest = deferred<Build>();

  serve(
    routes({
      'POST /api/v1/code/plugin-stage-jobs': () => startRequest.promise,
      'GET /api/v1/code/plugin-stage-jobs/stage-busy': {
        status: 'ready',
        source: communityInput.source,
        logs: 'done',
        manifest,
        bundle_digest: build.bundle_digest,
        suggested_origins: [{ origin: 'https://example.test', confidence: 'high', reason: 'Provider API' }]
      },
      'GET /api/v1/code/plugin-builds': { items: [] },
      'POST /api/v1/code/plugin-stage-jobs/stage-busy/approve': () => approveRequest.promise
    }),
    ['manage_plugins', 'read']
  );

  const onClose = vi.fn();
  const onApproved = vi.fn();
  const { target } = mountWithState(
    StageAndApproveDrawer,
    { input: communityInput, maxBytes: 1024, onClose, onApproved },
    { attach: true }
  );

  // Blocked while startStage is in flight.
  await eventually(() => {
    const closeButton = target.querySelector<HTMLButtonElement>('button[aria-label="Close"]');
    expect(closeButton?.disabled).toBe(true);
  });
  const startCancel = new Event('cancel', { cancelable: true });
  target.querySelector('dialog')?.dispatchEvent(startCancel);
  expect(startCancel.defaultPrevented).toBe(true);
  expect(onClose).not.toHaveBeenCalled();

  startRequest.resolve({ id: 'stage-busy' });

  await eventually(() => expect(findButton(target, 'Approve installation')?.disabled).toBe(false));

  // Trigger approveStage and verify close is blocked while approval is in flight.
  clickButton(target, 'Approve installation');
  await eventually(() => {
    const closeButton = target.querySelector<HTMLButtonElement>('button[aria-label="Close"]');
    expect(closeButton?.disabled).toBe(true);
  });
  const approveCancel = new Event('cancel', { cancelable: true });
  target.querySelector('dialog')?.dispatchEvent(approveCancel);
  expect(approveCancel.defaultPrevented).toBe(true);
  expect(onClose).not.toHaveBeenCalled();

  approveRequest.resolve(build);
  await eventually(() => expect(onApproved).toHaveBeenCalledWith(build));
});
