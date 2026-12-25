import { flushSync } from 'svelte';
import { expect, it, onTestFinished, vi } from 'vitest';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import { createHeaders } from '#lib/management/http.js';
import { codeRunner } from '../test/fixtures.js';
import RunnerPanel from './RunnerPanel.svelte';
import type { Result } from './api.js';

vi.mock('#lib/components/confirm.js', () => ({ confirmAction: vi.fn() }));

const status: Result['status'] = {
  signed_in: false,
  methods: [{ type: 'oauth', label: 'Browser' }],
  models: [],
  fallback: false,
  usage: false,
  actions: false,
  checkin: false,
  renews: false
};

const runner = codeRunner({ status });

it('keeps the selected sign-in method and request identity on retry', async () => {
  const start = vi
    .fn<(request: Request) => Response | Result>()
    .mockReturnValueOnce(problem(503, 'Try again'))
    .mockReturnValue({ status, message: 'Started' });
  serve(
    routes({
      'GET /api/v1/code/plugin-runners': { items: [runner] },
      'POST /api/v1/code/plugin-runners/runner/commands': start
    }),
    ['self', 'keys']
  );
  const { target } = mountWithState(
    RunnerPanel,
    { projectId: runner.project_id, canConfigure: true },
    { attach: true }
  );
  const method = () => findControl(target, 'Sign-in method', HTMLSelectElement);
  setFieldValue(await eventually(method), '0');
  clickButton(target, 'Sign in');
  await eventually(() => expect(target.textContent).toContain('Try again'));
  expect(method().value).toBe('0');
  clickButton(target, 'Sign in');
  await eventually(() => expect(target.textContent).toContain('Started'));
  const [requestIdHeader] = Object.keys(createHeaders(''));
  const [first, second] = start.mock.calls.map(([request]) => request.headers.get(requestIdHeader));
  expect(first).toBeTruthy();
  expect(second).toBe(first);
});

it('polls for fresh logs only while the drawer is open', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  onTestFinished(() => {
    vi.useRealTimers();
  });
  const logs = vi
    .fn()
    .mockReturnValueOnce({ stdout: 'starting', blocked_origins: [] })
    .mockReturnValue({ stdout: 'connected', blocked_origins: [] });
  serve(
    routes({
      'GET /api/v1/code/plugin-runtime': { enabled: true },
      'GET /api/v1/code/plugin-runners': { items: [codeRunner({ execution_mode: 'container' })] },
      'GET /api/v1/code/plugin-runners/runner/logs': logs
    }),
    ['self', 'manage_plugins']
  );
  const { target } = mountWithState(RunnerPanel, { projectId: 'project', canConfigure: true }, { attach: true });
  await eventually(() => expect(findButton(target, 'Logs & Egress')).toBeDefined());
  clickButton(target, 'Logs & Egress');
  await eventually(() => expect(target.textContent).toContain('starting'));
  await vi.advanceTimersByTimeAsync(3000);
  await eventually(() => expect(target.textContent).toContain('connected'));
  target.querySelector('dialog')?.close();
  await eventually(() => expect(target.querySelector('dialog')).toBeNull());
  await vi.advanceTimersByTimeAsync(3000);
  expect(logs).toHaveBeenCalledTimes(2);
});

it('pauses and resumes 10-second polling for active managed container runners and resets paused on projectId change', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  onTestFinished(() => {
    vi.useRealTimers();
  });

  const project1Runners = vi
    .fn()
    .mockReturnValue({
      items: [codeRunner({ id: 'r1', project_id: 'project-1', placement: 'managed', execution_mode: 'container' })]
    });
  const project2Runners = vi
    .fn()
    .mockReturnValue({
      items: [codeRunner({ id: 'r2', project_id: 'project-2', placement: 'managed', execution_mode: 'container' })]
    });

  serve(
    routes({
      'GET /api/v1/code/plugin-runtime': { enabled: true },
      'GET /api/v1/code/plugin-runners': (request) => {
        const projectId = new URL(request.url).searchParams.get('project_id');
        return projectId === 'project-2' ? project2Runners() : project1Runners();
      }
    }),
    ['self', 'manage_plugins']
  );

  const props = $state({ projectId: 'project-1', canConfigure: true });
  const { target } = mountWithState(RunnerPanel, props, { attach: true });

  await eventually(() => expect(project1Runners).toHaveBeenCalledTimes(1));
  await eventually(() => expect(findButton(target, 'Pause updates')).toBeDefined());

  const liveRegion = () => target.querySelector('[role="status"]')!;
  expect(target.querySelector('.inline-status')?.textContent).toContain('Refreshes every 10 seconds.');
  expect(liveRegion().textContent).toBe('');

  // Background poll stays silent in role="status".
  await vi.advanceTimersByTimeAsync(10_000);
  await eventually(() => expect(project1Runners).toHaveBeenCalledTimes(2));
  expect(liveRegion().textContent).toBe('');

  // Pause stops 10-second polling and announces pause.
  clickButton(target, 'Pause updates');
  expect(findButton(target, 'Resume updates')?.getAttribute('aria-pressed')).toBe('true');
  expect(liveRegion().textContent).toBe('Live updates paused.');

  await vi.advanceTimersByTimeAsync(20_000);
  expect(project1Runners).toHaveBeenCalledTimes(2);

  // Manual Refresh status works while paused and announces completion once.
  clickButton(target, 'Refresh status');
  await eventually(() => {
    expect(project1Runners).toHaveBeenCalledTimes(3);
    expect(liveRegion().textContent).toContain('Refreshed.');
  });

  // Resuming restarts 10-second polling.
  clickButton(target, 'Resume updates');
  expect(findButton(target, 'Pause updates')?.getAttribute('aria-pressed')).toBe('false');
  expect(liveRegion().textContent).toBe('Live updates resumed.');

  await vi.advanceTimersByTimeAsync(10_000);
  await eventually(() => expect(project1Runners).toHaveBeenCalledTimes(4));

  // Pause again, then switch projectId: paused resets and polling resumes for the new project.
  clickButton(target, 'Pause updates');
  expect(findButton(target, 'Resume updates')?.getAttribute('aria-pressed')).toBe('true');

  props.projectId = 'project-2';
  flushSync();

  await eventually(() => expect(project2Runners).toHaveBeenCalledTimes(1));
  await eventually(() => expect(findButton(target, 'Pause updates')?.getAttribute('aria-pressed')).toBe('false'));
  expect(liveRegion().textContent).toBe('');

  await vi.advanceTimersByTimeAsync(10_000);
  await eventually(() => expect(project2Runners).toHaveBeenCalledTimes(2));
});

it('keeps polling disabled and omits the 10-second interval claim when no active managed container runner exists', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  onTestFinished(() => {
    vi.useRealTimers();
  });

  const runnersHandler = vi
    .fn()
    .mockReturnValue({
      items: [codeRunner({ id: 'r1', project_id: 'project-1', placement: 'paired', execution_mode: 'external' })]
    });

  serve(routes({ 'GET /api/v1/code/plugin-runners': runnersHandler }), ['self', 'keys']);

  const { target } = mountWithState(RunnerPanel, { projectId: 'project-1', canConfigure: true }, { attach: true });

  await eventually(() => expect(runnersHandler).toHaveBeenCalledTimes(1));
  await eventually(() => expect(findButton(target, 'Refresh status')).toBeDefined());

  expect(findButton(target, 'Pause updates')).toBeUndefined();
  expect(findButton(target, 'Resume updates')).toBeUndefined();
  expect(target.querySelector('.inline-status')?.textContent ?? '').not.toContain('Refreshes every 10 seconds.');

  await vi.advanceTimersByTimeAsync(20_000);
  expect(runnersHandler).toHaveBeenCalledTimes(1);
});
