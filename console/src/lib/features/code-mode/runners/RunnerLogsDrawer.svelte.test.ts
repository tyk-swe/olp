import { flushSync } from 'svelte';
import { expect, it, onTestFinished, vi } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import { codeRunner } from '../test/fixtures.js';
import RunnerLogsDrawer from './RunnerLogsDrawer.svelte';

it('pauses and resumes 3-second log polling and resets paused state when switching runner IDs', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  onTestFinished(() => {
    vi.useRealTimers();
  });

  const firstLogs = vi
    .fn()
    .mockReturnValueOnce({ stdout: 'runner-1 line 1', stderr: '', blocked_origins: [] })
    .mockReturnValue({ stdout: 'runner-1 line 2', stderr: '', blocked_origins: [] });
  const secondLogs = vi
    .fn()
    .mockReturnValueOnce({ stdout: 'runner-2 line 1', stderr: '', blocked_origins: [] })
    .mockReturnValue({ stdout: 'runner-2 line 2', stderr: '', blocked_origins: [] });

  serve(
    routes({
      'GET /api/v1/code/plugin-runners/runner-1/logs': firstLogs,
      'GET /api/v1/code/plugin-runners/runner-2/logs': secondLogs
    }),
    ['self', 'manage_plugins']
  );

  const props = $state({
    runner: codeRunner({ id: 'runner-1', name: 'Runner One', execution_mode: 'container' }),
    onClose: vi.fn()
  });

  const { target } = mountWithState(RunnerLogsDrawer, props, { attach: true });

  await eventually(() => expect(target.textContent).toContain('runner-1 line 1'));
  expect(firstLogs).toHaveBeenCalledTimes(1);

  const liveRegion = () => target.querySelector('[role="status"]')!;
  expect(liveRegion().textContent).toBe('');

  // Pause stops 3-second polling and announces pause.
  clickButton(target, 'Pause updates');
  const resumeButton = findButton(target, 'Resume updates');
  expect(resumeButton).toBeDefined();
  expect(resumeButton?.hasAttribute('aria-pressed')).toBe(false);
  expect(liveRegion().textContent).toBe('Live updates paused.');

  await vi.advanceTimersByTimeAsync(6_000);
  expect(firstLogs).toHaveBeenCalledTimes(1);

  // Manual refresh works while paused.
  clickButton(target, 'Refresh logs');
  await eventually(() => {
    expect(firstLogs).toHaveBeenCalledTimes(2);
    expect(target.textContent).toContain('runner-1 line 2');
    expect(liveRegion().textContent).toContain('Refreshed.');
  });

  // Switching to a different runner ID resets paused state and resumes polling.
  props.runner = codeRunner({ id: 'runner-2', name: 'Runner Two', execution_mode: 'container' });
  flushSync();

  await eventually(() => expect(target.textContent).toContain('runner-2 line 1'));
  const pauseButton = findButton(target, 'Pause updates');
  expect(pauseButton).toBeDefined();
  expect(pauseButton?.hasAttribute('aria-pressed')).toBe(false);
  expect(liveRegion().textContent).toBe('');

  await vi.advanceTimersByTimeAsync(3_000);
  await eventually(() => {
    expect(secondLogs).toHaveBeenCalledTimes(2);
    expect(target.textContent).toContain('runner-2 line 2');
  });
});

it('resets paused state when closed', async () => {
  const onClose = vi.fn();
  serve(
    routes({ 'GET /api/v1/code/plugin-runners/runner/logs': { stdout: 'hello', stderr: '', blocked_origins: [] } }),
    ['self', 'manage_plugins']
  );

  const { target } = mountWithState(
    RunnerLogsDrawer,
    { runner: codeRunner({ execution_mode: 'container' }), onClose },
    { attach: true }
  );

  await eventually(() => expect(target.textContent).toContain('hello'));
  clickButton(target, 'Pause updates');
  const resumeButton = findButton(target, 'Resume updates');
  expect(resumeButton).toBeDefined();
  expect(resumeButton?.hasAttribute('aria-pressed')).toBe(false);

  target.querySelector('dialog')?.close();
  flushSync();

  expect(onClose).toHaveBeenCalledOnce();
  const pauseButton = findButton(target, 'Pause updates');
  expect(pauseButton).toBeDefined();
  expect(pauseButton?.hasAttribute('aria-pressed')).toBe(false);
});
