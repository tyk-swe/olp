import { expect, it, vi } from 'vitest';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import { codePool, codeRoute } from '../test/fixtures';
import RouteKey from './RouteKey.svelte';

const label = 'Create key for this route';
const route = codeRoute();
const pool = codePool({ owner_user_id: 'owner', api_key_ids: ['earlier'], account_weights: { 'acc-1': 3 } });
const key = { id: 'new', secret: 'one-time-value' };
const saved = { ...pool, etag: 'updated', api_key_ids: [...pool.api_key_ids, key.id] };

function renderKey() {
  const onAssigned = vi.fn();
  const onBusyChange = vi.fn();
  const { target } = mountWithState(RouteKey, { route, pool, onAssigned, onBusyChange }, { attach: true });
  return { target, onAssigned, onBusyChange };
}

it('shows the route-only key during assignment and retries the pool update without losing the secret', async () => {
  const writeText = vi.fn(async () => {});
  vi.stubGlobal('navigator', { clipboard: { writeText } });
  const pending = Promise.withResolvers<Response>();
  const create = vi.fn<(request: Request) => typeof key>(() => key);
  const update = vi
    .fn<(request: Request) => Response | Promise<Response>>(() => json(saved))
    .mockImplementationOnce(() => pending.promise);
  serve(routes({ 'POST /api/v1/api-keys': create, [`PUT /api/v1/code/pools/${pool.id}`]: update }), [
    'keys',
    'configure'
  ]);
  const { target, onAssigned, onBusyChange } = renderKey();
  clickButton(target, label);
  await eventually(() => expect(target.querySelector('dialog code')?.textContent).toBe(key.secret));
  expect(onBusyChange).toHaveBeenLastCalledWith(true);
  expect(await create.mock.calls[0][0].json()).toMatchObject({
    project_id: route.project_id,
    scopes: ['inference'],
    allowed_routes: [route.slug]
  });
  pending.resolve(problem(503, 'Try again'));
  await eventually(() => expect(findButton(target, 'Retry assignment')).toBeDefined());
  clickButton(target, 'Retry assignment');
  await eventually(() => expect(target.textContent).toContain('Key assigned'));
  expect(await update.mock.calls[1][0].json()).toEqual({
    project_id: pool.project_id,
    name: pool.name,
    kind: pool.kind,
    owner_user_id: pool.owner_user_id,
    account_ids: pool.account_ids,
    account_weights: pool.account_weights,
    api_key_ids: saved.api_key_ids
  });
  clickButton(target, 'Copy key');
  expect(writeText).toHaveBeenCalledWith(key.secret);
  clickButton(target, 'I have saved the key');
  await eventually(() => expect(onAssigned).toHaveBeenCalledWith(saved));
  expect(target.textContent).not.toContain(key.secret);
  expect(onBusyChange).toHaveBeenLastCalledWith(false);
  expect(create).toHaveBeenCalledTimes(1);
});

it('recognizes an already assigned key after a conflict even after the secret was dismissed', async () => {
  const create = vi.fn(() => key);
  const update = vi.fn(() => problem(412, 'Changed', 'https://openllmproxy.dev/problems/etag_mismatch'));
  serve(
    routes({
      'POST /api/v1/api-keys': create,
      [`PUT /api/v1/code/pools/${pool.id}`]: update,
      'GET /api/v1/code/pools': { items: [saved], next_cursor: null }
    }),
    ['keys', 'configure', 'read']
  );
  const { target, onAssigned } = renderKey();
  clickButton(target, label);
  await eventually(() => expect(findButton(target, 'Retry assignment')).toBeDefined());
  clickButton(target, 'I have saved the key');
  await eventually(() => expect(target.querySelector('dialog')).toBeNull());
  clickButton(target, 'Retry assignment');
  await eventually(() => expect(onAssigned).toHaveBeenCalledWith(saved));
  expect(create).toHaveBeenCalledTimes(1);
  expect(update).toHaveBeenCalledTimes(1);
  expect(target.textContent).not.toContain(key.secret);
});

it.each(['keys', 'configure'] as const)('blocks creation with only %s permission', (operation) => {
  serve(routes({}), [operation]);
  const { target } = renderKey();
  expect(target.textContent).toContain('permission');
  expect(findButton(target, label)).toBeUndefined();
});

it('blocks duplicate clicks and lets the user retry a failed creation', async () => {
  const create = vi.fn(() => json(key)).mockImplementationOnce(() => problem(503, 'Unavailable'));
  const update = vi.fn(() => saved);
  serve(routes({ 'POST /api/v1/api-keys': create, [`PUT /api/v1/code/pools/${pool.id}`]: update }), [
    'keys',
    'configure'
  ]);
  const { target } = renderKey();
  clickButton(target, label);
  clickButton(target, label);
  await eventually(() => expect(target.querySelector('[role=alert]')?.textContent).toContain('Unavailable'));
  expect(create).toHaveBeenCalledTimes(1);
  expect(update).not.toHaveBeenCalled();
  clickButton(target, label);
  await eventually(() => expect(target.querySelector('dialog code')?.textContent).toBe(key.secret));
  expect(update).toHaveBeenCalledTimes(1);
});
