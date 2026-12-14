import { expect, it, vi } from 'vitest';
import { confirmAction } from '#lib/components/confirm.js';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import { createHeaders } from '#lib/management/http.js';
import { codePool, codeRunner } from '../test/fixtures.js';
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
  clickButton(target, 'Runner providers');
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

it('loads only on demand for a Keys user and keeps paired sign-in in the terminal', async () => {
  const list = vi.fn((request: Request) => ({
    items: [{ ...runner, project_id: new URL(request.url).searchParams.get('project_id'), placement: 'paired' }]
  }));
  serve(routes({ 'GET /api/v1/code/plugin-runners': list }), ['self', 'keys']);
  const { target } = mountWithState(RunnerPanel, { projectId: 'project', canConfigure: false });
  expect(list).not.toHaveBeenCalled();
  clickButton(target, 'Runner providers');
  await eventually(() => expect(target.textContent).toContain('olp-runner login --account DIR'));
  expect(target.textContent).toContain('serve --account DIR --server URL');
  expect(findButton(target, 'Pair runner')).toBeDefined();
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
  clickButton(target, 'Runner providers');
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
  expect(findControl(target, 'Sign-in method', HTMLSelectElement).value).toBe('');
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
    clickButton(target, 'Runner providers');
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
  clickButton(target, 'Runner providers');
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
