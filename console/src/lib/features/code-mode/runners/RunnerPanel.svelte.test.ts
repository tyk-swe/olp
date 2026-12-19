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
