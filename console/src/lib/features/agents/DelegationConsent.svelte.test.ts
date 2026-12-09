import { expect, it, onTestFinished, vi } from 'vitest';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import DelegationConsent from './DelegationConsent.svelte';

it('lets the user verify again after a linked consent grant expires', async () => {
  const writes = vi.fn();
  const originalURL = window.location.href;
  window.history.replaceState(null, '', '?reauthenticated=agent_delegation&resource_id=consumer');
  onTestFinished(() => window.history.replaceState(null, '', originalURL));
  serve(
    routes({
      'GET /api/v1/profile': { access_scope: 'global' },
      'GET /api/v1/api-keys': {
        items: [
          { id: 'consumer', project_id: 'project', name: 'Consumer key', scopes: ['delegate'] },
          { id: 'agent', project_id: 'project', name: 'Worker', scopes: [], workload_issuer_id: 'issuer' }
        ]
      },
      'GET /api/v1/delegation-options': { agents: [{ id: 'agent', allowed_routes: ['example-route'] }] },
      'POST /api/v1/profile/reauthenticate': async (request) => {
        writes(new URL(request.url).pathname, await request.json());
      },
      'POST /api/v1/delegation-consents': async (request) => {
        writes(new URL(request.url).pathname, await request.json());
        return writes.mock.calls.length === 1
          ? problem(428, 'Verify your identity again', 'https://openllmproxy.dev/problems/reauthentication_required')
          : { id: 'new-consent' };
      }
    }),
    ['read', 'keys', 'self']
  );
  const { target } = mountWithState(DelegationConsent, {});
  await eventually(() => expect(target.querySelector('option[value="agent"]')).not.toBeNull());
  expect(target.querySelector('input[type=password]')).toBeNull();
  setFieldValue(findControl(target, 'Agent workload', HTMLSelectElement), 'agent');
  setFieldValue(findControl(target, 'Allowed inference routes'), 'example-route');
  clickButton(target, 'Confirm agent access');
  await eventually(() =>
    expect(target.querySelector('[role=alert]')?.textContent).toContain('Verify your identity again')
  );
  expect(findButton(target, 'Verify with linked identity')?.disabled).toBe(false);
  setFieldValue(findControl(target, 'Current password'), 'example-password');
  clickButton(target, 'Confirm agent access');
  await eventually(() => expect(writes).toHaveBeenCalledTimes(3));
  expect(writes.mock.calls[1]).toEqual([
    '/api/v1/profile/reauthenticate',
    { current_password: 'example-password', purpose: 'agent_delegation', resource_id: 'consumer' }
  ]);
  expect(writes.mock.calls[2]).toEqual(writes.mock.calls[0]);
});
