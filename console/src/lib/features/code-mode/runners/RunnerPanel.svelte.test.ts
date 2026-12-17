import { expect, it, onTestFinished, vi } from 'vitest';
import { confirmAction } from '#lib/components/confirm.js';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import { createHeaders } from '#lib/management/http.js';
import { pluginBuild, codePool, codeRunner } from '../test/fixtures.js';
import RunnerPanel from './RunnerPanel.svelte';
import type { Runner, Result } from './api.js';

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

it('shows an empty list when all runners belong to other users or projects', async () => {
  serve(
    routes({
      'GET /api/v1/code/plugin-runners': {
        items: [codeRunner({ owner_id: 'another' }), codeRunner({ project_id: 'outside' })]
      }
    }),
    ['self', 'keys']
  );
  const { target } = mountWithState(RunnerPanel, { projectId: runner.project_id, canConfigure: false });
  clickButton(target, 'Runner providers');
  await eventually(() => expect(target.textContent).toContain('No runners paired'));
});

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

it('automatically opens for a Keys user with a runner and keeps paired sign-in in the terminal', async () => {
  const list = vi.fn((request: Request) => ({
    items: [{ ...runner, project_id: new URL(request.url).searchParams.get('project_id'), placement: 'paired' }]
  }));
  serve(routes({ 'GET /api/v1/code/plugin-runners': list }), ['self', 'keys']);
  const { target } = mountWithState(RunnerPanel, { projectId: 'project', canConfigure: false });
  await eventually(() => expect(target.textContent).toContain('olp-runner login --account DIR'));
  expect(target.textContent).toContain('serve --account DIR --server URL');
  expect(findButton(target, 'Add plugin account')).toBeDefined();
  expect(findButton(target, 'Sign in')).toBeUndefined();
});

it('masks managed answers, sends the current step and drops a refused prompt', async () => {
  const posted = vi.fn();
  serve(
    routes({
      'GET /api/v1/code/plugin-runners': () => ({
        items: [{ ...runner, discovered_at: new Date(posted.mock.calls.length * 1000).toISOString() }]
      }),
      'POST /api/v1/code/plugin-runners/runner/commands': async (request) => {
        posted(await request.json());
        if (posted.mock.calls.length > 1) return problem(409, 'Expired step');
        return {
          status,
          step: 'first',
          url: 'https://example.test/login',
          message: 'Approve in browser',
          prompt: { type: 'password', key: 'code', message: 'Authorization code' }
        } satisfies Result;
      }
    }),
    ['self', 'keys']
  );
  const { target } = mountWithState(RunnerPanel, { projectId: 'project', canConfigure: true }, { attach: true });
  const method = await eventually(() => findControl(target, 'Sign-in method', HTMLSelectElement));
  setFieldValue(method, '0');
  clickButton(target, 'Sign in');
  const input = await eventually(() => findControl(target, 'Authorization code'));
  expect(input.type).toBe('password');
  expect(target.querySelector('a')?.href).toBe('https://example.test/login');
  setFieldValue(input, '   ');
  clickButton(target, 'Continue');
  expect(target.textContent).toContain('Enter an answer.');
  expect(posted).toHaveBeenCalledOnce();
  setFieldValue(input, 'transient');
  clickButton(target, 'Continue');
  await eventually(() => expect(target.textContent).toContain('Expired step'));
  expect(posted.mock.calls).toEqual([
    [{ kind: 'start', method: 0 }],
    [{ kind: 'answer', step: 'first', answer: 'transient' }]
  ]);
  expect(target.querySelector('input[type=password], a')).toBeNull();
  expect(findControl(target, 'Sign-in method', HTMLSelectElement).value).toBe('0');
});

it.each(['included', 'metered'] as const)(
  'clears models on protocol changes and requires explicit %s billing',
  async (billing) => {
    const activate = vi.fn();
    const ready: Runner = {
      ...runner,
      placement: 'paired',
      signed_in: true,
      status: {
        ...status,
        signed_in: true,
        models: [
          { id: 'translated', protocol: 'gemini' },
          { id: 'shared', protocol: 'chat' },
          { id: 'shared', protocol: 'messages' },
          { id: 'second', protocol: 'messages' }
        ]
      }
    };
    serve(
      routes({
        'GET /api/v1/code/plugin-runners': () => ({
          items: [{ ...ready, ...(activate.mock.calls.length ? { profile_id: 'active', billing } : {}) }]
        }),
        'POST /api/v1/code/plugin-runners/runner/activate': async (request) => {
          activate(await request.json());
          return { id: ready.id };
        }
      }),
      ['self', 'keys']
    );
    const { target } = mountWithState(RunnerPanel, { projectId: 'project', canConfigure: false }, { attach: true });
    const protocol = await eventually(() => findControl(target, 'Protocol', HTMLSelectElement));
    setFieldValue(protocol, 'gemini');
    expect(protocol.selectedOptions[0].textContent).toBe('Google Gemini');
    expect([...findControl(target, 'Billing', HTMLSelectElement).options].map((option) => option.value)).toEqual([
      '',
      'included'
    ]);
    setFieldValue(protocol, 'chat');
    findControl(target, 'shared').click();
    setFieldValue(protocol, 'messages');
    expect(findControl(target, 'shared').checked).toBe(false);
    clickButton(target, 'Activate account');
    expect(target.textContent).toContain('Select at least one');
    findControl(target, 'second').click();
    clickButton(target, 'Activate account');
    expect(activate).not.toHaveBeenCalled();
    expect(target.textContent).toContain('Choose how these models are billed');
    const choice = findControl(target, 'Billing', HTMLSelectElement);
    expect(choice.value).toBe('');
    setFieldValue(choice, billing);
    clickButton(target, 'Activate account');
    await eventually(() => expect(target.textContent).toContain('Ask a project manager to create a personal pool'));
    expect(target.textContent?.toLowerCase()).toContain(billing);
    expect(activate.mock.calls).toEqual([[{ protocol: 'messages', models: ['second'], billing }]]);
    expect(findButton(target, 'Activate account')).toBeUndefined();
  }
);

it('lets a Keys user attach only to their own personal pools in this project and confirms removal', async () => {
  const active: Runner = { ...runner, placement: 'paired', signed_in: true, profile_id: 'profile' };
  const pool = codePool({ project_id: runner.project_id, owner_user_id: runner.owner_id, name: 'Mine' });
  const update = vi.fn();
  serve(
    routes({
      'GET /api/v1/code/plugin-runners': { items: [active] },
      'GET /api/v1/code/pools': () => ({
        items: [
          { ...pool, account_ids: update.mock.calls.length === 1 ? [runner.id] : [] },
          { ...pool, id: 'other', name: 'Another owner', owner_user_id: 'other' },
          { ...pool, id: 'shared', name: 'Team', kind: 'shared' },
          { ...pool, id: 'outside', name: 'Outside', project_id: 'other' }
        ]
      }),
      'POST /api/v1/code/plugin-runners/runner/personal-pools': async (request) => {
        update(await request.json());
        return { id: runner.id };
      }
    }),
    ['read', 'self', 'keys']
  );
  const { target } = mountWithState(RunnerPanel, { projectId: 'project', canConfigure: false });
  await eventually(() => expect(target.textContent).toContain('Attach to Mine'));
  expect(target.textContent).not.toMatch(/Another owner|Team|Outside/);
  clickButton(target, 'Attach to Mine');
  await eventually(() => expect(findButton(target, 'Detach from Mine')).toBeDefined());
  expect(update).toHaveBeenCalledWith({ pool_id: pool.id, attached: true });
  vi.mocked(confirmAction).mockResolvedValueOnce(false).mockResolvedValueOnce(true);
  clickButton(target, 'Detach from Mine');
  await Promise.resolve();
  expect(update).toHaveBeenCalledOnce();
  clickButton(target, 'Detach from Mine');
  await eventually(() => expect(target.textContent).toContain('Attach to Mine'));
  expect(update).toHaveBeenLastCalledWith({ pool_id: pool.id, attached: false });
});

it('keeps a linked build in local pairing for a Keys user without plugin access', async () => {
  const list = vi.fn(() => ({ items: [] }));
  const runtime = vi.fn(() => ({ enabled: true }));
  serve(
    routes({
      'GET /api/v1/code/plugin-builds': list,
      'GET /api/v1/code/plugin-registry': list,
      'GET /api/v1/code/plugin-runtime': runtime
    }),
    ['self', 'keys']
  );
  const { target } = mountWithState(
    RunnerPanel,
    { projectId: 'project', canConfigure: false, initialRunner: { buildId: 'linked', local: false } },
    { attach: true }
  );
  await eventually(() => expect(findControl(target, 'Approved build ID').value).toBe('linked'));
  expect(findButton(target, 'Generate connect command')).toBeDefined();
  expect(findButton(target, 'Launch & Connect')).toBeUndefined();
  expect(list).not.toHaveBeenCalled();
  expect(runtime).not.toHaveBeenCalled();
});

it('prefills a linked build and lets the user add another account from installed plugins', async () => {
  const other = pluginBuild();
  const linked = pluginBuild({ id: 'linked', manifest: { ...other.manifest, name: 'Studio', providers: ['studio'] } });
  const launch = vi.fn();
  serve(
    routes({
      'GET /api/v1/code/plugin-runtime': { enabled: true, healthy: true, driver: 'docker' },
      'GET /api/v1/code/plugin-runners': { items: [] },
      'GET /api/v1/code/plugin-builds': { items: [other, linked] },
      'POST /api/v1/code/plugin-runners/managed': async (request) => {
        launch(await request.json());
        return { id: 'runner' };
      }
    }),
    ['self', 'manage_plugins']
  );
  const { target } = mountWithState(
    RunnerPanel,
    { projectId: 'project', canConfigure: true, initialRunner: { buildId: linked.id, local: false } },
    { attach: true }
  );
  const build = () => findControl(target, 'Approved build', HTMLSelectElement).value;
  await eventually(() => expect(build()).toBe(linked.id));
  expect(findControl(target, 'Account name').value).toBe('studio');
  expect(launch).not.toHaveBeenCalled();
  clickButton(target, 'Launch & Connect');
  await eventually(() =>
    expect(launch).toHaveBeenCalledWith({
      project_id: 'project',
      build_id: linked.id,
      provider: 'studio',
      name: 'studio'
    })
  );
  await eventually(() => expect(findButton(target, 'Launch & Connect')).toBeUndefined());
  clickButton(target, 'Add plugin account');
  setFieldValue(await eventually(() => findControl(target, 'Search installed plugins')), 'studio');
  await eventually(() => expect(findButton(target, 'Add account')).toBeDefined());
  clickButton(target, 'Add account');
  await eventually(() => expect(build()).toBe(linked.id));
  setFieldValue(findControl(target, 'Account name'), 'Second');
  clickButton(target, 'Launch & Connect');
  await eventually(() =>
    expect(launch).toHaveBeenLastCalledWith({
      project_id: 'project',
      build_id: linked.id,
      provider: 'studio',
      name: 'Second'
    })
  );
});

it('generates a single local command for the selected provider without sending managed options', async () => {
  const build = pluginBuild();
  const create = vi.fn<(request: Request) => { code: string; expires_at: string }>(() => ({
    code: 'one-time',
    expires_at: '2025-01-01T00:00:00Z'
  }));
  serve(
    routes({
      'GET /api/v1/code/plugin-runtime': { enabled: true },
      'GET /api/v1/code/plugin-builds': {
        items: [
          { ...build, manifest: { ...build.manifest, providers: ['sample', 'second'] } },
          pluginBuild({ id: 'public', egress_mode: 'public_https' })
        ]
      },
      'POST /api/v1/code/plugin-connect-tokens': create
    }),
    ['self', 'keys', 'manage_plugins']
  );
  const { target } = mountWithState(RunnerPanel, { projectId: 'project', canConfigure: true }, { attach: true });
  await eventually(() => expect(findButton(target, 'Add plugin account')?.disabled).toBe(false));
  clickButton(target, 'Add plugin account');
  await eventually(() => expect(findButton(target, 'Add account')).toBeDefined());
  findControl(target, 'Connect Local Computer').click();
  const provider = await eventually(() => findControl(target, 'Provider', HTMLSelectElement));
  expect(target.textContent).toContain('Local pairing requires an explicit origin allowlist');
  expect(findControl(target, 'Approved build', HTMLSelectElement).value).toBe(build.id);
  setFieldValue(provider, 'second');
  setFieldValue(findControl(target, 'Account name'), 'Desktop');
  clickButton(target, 'Generate connect command');
  await eventually(() =>
    expect(target.textContent).toContain(`olp-runner connect --server ${location.origin} --code one-time`)
  );
  expect(await create.mock.calls[0][0].json()).toEqual({
    project_id: 'project',
    build_id: 'build',
    provider: 'second',
    name: 'Desktop'
  });
});

it('operates a container, upgrades in place and allows a blocked origin from its logs', async () => {
  const build = pluginBuild();
  const newer = pluginBuild({ id: 'next', approved_at: '2025-02-01T00:00:00Z' });
  const lifecycle = vi.fn();
  const upgrade = vi.fn();
  const allow = vi.fn();
  const retry = vi.fn(() => ({ status }));
  const origin = 'https://blocked.test';
  serve(
    routes({
      'GET /api/v1/code/plugin-runtime': { enabled: true },
      'GET /api/v1/code/plugin-runners': () => ({
        items: [
          codeRunner({
            execution_mode: 'container',
            runtime_state: lifecycle.mock.calls.length === 1 ? 'stopped' : 'running',
            online: lifecycle.mock.calls.length !== 1,
            signed_in: true
          })
        ]
      }),
      'GET /api/v1/code/plugin-builds': { items: [build, newer] },
      'POST /api/v1/code/plugin-runners/runner/lifecycle': async (request) => {
        lifecycle(await request.json());
        return { id: runner.id };
      },
      'POST /api/v1/code/plugin-runners/runner/upgrade': async (request) => {
        upgrade(await request.json());
        return {
          id: runner.id,
          republish_required: true,
          affected_routes: [
            { id: 'one', slug: 'chat' },
            { id: 'two', slug: 'editor' }
          ]
        };
      },
      'GET /api/v1/code/plugin-runners/runner/logs': {
        stdout: 'connected',
        stderr: 'denied',
        truncated: true,
        blocked_origins: [{ origin, method: 'POST', occurred_at: build.approved_at }]
      },
      'PATCH /api/v1/code/plugin-builds/build/permissions': async (request) => {
        allow(await request.json());
        return build;
      },
      'POST /api/v1/code/plugin-runners/runner/commands': retry
    }),
    ['self', 'manage_plugins']
  );
  const { target } = mountWithState(RunnerPanel, { projectId: 'project', canConfigure: true }, { attach: true });
  for (const label of ['Stop', 'Start', 'Restart', 'Upgrade']) {
    await eventually(() => expect(findButton(target, label)?.disabled).toBe(false));
    clickButton(target, label);
  }
  expect(lifecycle.mock.calls).toEqual([[{ action: 'stop' }], [{ action: 'start' }], [{ action: 'restart' }]]);
  setFieldValue(await eventually(() => findControl(target, 'Approved build', HTMLSelectElement)), 'next');
  setFieldValue(findControl(target, 'Options JSON', HTMLTextAreaElement), '{"enabled":true}');
  clickButton(target, 'Upgrade & restart');
  await eventually(() => expect(upgrade).toHaveBeenCalledWith({ build_id: 'next', options: { enabled: true } }));
  await eventually(() => expect(target.querySelector('dialog')?.textContent).toContain('Republish'));
  expect([...target.querySelectorAll('dialog li')].map((item) => item.textContent)).toEqual(['chat', 'editor']);
  expect(target.querySelector('dialog a')?.getAttribute('href')).toMatch(/code-mode$/);
  target.querySelector('dialog')?.close();
  await eventually(() => expect(target.querySelector('dialog')).toBeNull());
  clickButton(target, 'Logs & Egress');
  await eventually(() => expect(findButton(target, 'Allow origin & retry')).toBeDefined());
  expect(target.textContent).toContain('denied');
  expect(target.textContent).toContain(origin);
  clickButton(target, 'Allow origin & retry');
  await eventually(() => expect(retry).toHaveBeenCalledOnce());
  expect(allow).toHaveBeenCalledWith({ egress_mode: 'allowlist', allowed_origins: [...build.allowed_origins, origin] });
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

it('shows blocked requests and startup failures without offering build permissions to a Keys user', async () => {
  const build = pluginBuild();
  const list = vi.fn(() => ({ items: [build] }));
  const failed = codeRunner({
    execution_mode: 'container',
    runtime_state: 'error',
    online: false,
    last_error: 'Startup timed out',
    blocked_origins: [{ origin: 'https://blocked.test', method: 'GET', occurred_at: build.approved_at }]
  });
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  const stream = vi.fn();
  vi.stubGlobal('EventSource', stream);
  onTestFinished(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });
  const runners = vi
    .fn()
    .mockReturnValueOnce({
      items: [codeRunner({ execution_mode: 'container', runtime_state: 'running', signed_in: true })]
    })
    .mockReturnValue({ items: [failed] });
  serve(routes({ 'GET /api/v1/code/plugin-runners': runners, 'GET /api/v1/code/plugin-builds': list }), [
    'self',
    'keys'
  ]);
  const { target } = mountWithState(RunnerPanel, { projectId: 'project', canConfigure: false });
  await eventually(() => expect(target.textContent).toContain('Ready'));
  await vi.advanceTimersByTimeAsync(10000);
  await eventually(() => expect(target.textContent).toContain('Startup timed out'));
  expect(target.textContent).toContain('https://blocked.test');
  expect(findButton(target, 'Allow origin & retry')).toBeUndefined();
  expect(list).not.toHaveBeenCalled();
  expect(runners).toHaveBeenCalledTimes(2);
  expect(stream).not.toHaveBeenCalled();
});
