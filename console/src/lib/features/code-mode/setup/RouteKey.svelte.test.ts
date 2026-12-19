import { expect, it, vi } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { findButton, mountWithState } from '#test/mount.js';
import { codePool, codeRoute } from '../test/fixtures';
import RouteKey from './RouteKey.svelte';

const label = 'Create key for this route';
const route = codeRoute();
const pool = codePool({ owner_user_id: 'owner', api_key_ids: ['earlier'], account_weights: { 'acc-1': 3 } });

function renderKey() {
  const onAssigned = vi.fn();
  const onBusyChange = vi.fn();
  const { target } = mountWithState(RouteKey, { route, pool, onAssigned, onBusyChange }, { attach: true });
  return { target, onAssigned, onBusyChange };
}

it.each(['keys', 'configure'] as const)('blocks creation with only %s permission', (operation) => {
  serve(routes({}), [operation]);
  const { target } = renderKey();
  expect(target.textContent).toContain('permission');
  expect(findButton(target, label)).toBeUndefined();
});
