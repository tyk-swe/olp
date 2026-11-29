import { expect, it, onTestFinished, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton,
  findButton,
  mountWithState,
  setFieldValue
} from '#test/mount.js';
import DelegationConsent from './DelegationConsent.svelte';

it('lets the user verify again after a linked consent grant expires', async () => {
  const writes = vi.fn();
  const originalURL = window.location.href;
  window.history.replaceState(
    null,
    '',
    '?reauthenticated=agent_delegation&resource_id=consumer'
  );
  onTestFinished(() => window.history.replaceState(null, '', originalURL));
  serve(
    async (request) => {
      const { pathname } = new URL(request.url);
      if (pathname === '/api/v1/profile')
        return json({ access_scope: 'global' });
      if (pathname === '/api/v1/api-keys')
        return json({
          items: [
            {
              id: 'consumer',
              project_id: 'project',
              name: 'Consumer key',
              scopes: ['delegate']
            },
            {
              id: 'agent',
              project_id: 'project',
              name: 'Worker',
              scopes: [],
              workload_issuer_id: 'issuer'
            }
          ]
        });
      if (pathname === '/api/v1/delegation-options')
        return json({
          agents: [{ id: 'agent', allowed_routes: ['example-route'] }]
        });
      if (pathname === '/api/v1/profile/reauthenticate') {
        writes(pathname, await request.json());
        return new Response(null, { status: 204 });
      }
      if (pathname === '/api/v1/delegation-consents') {
        writes(pathname, await request.json());
        return writes.mock.calls.length === 1
          ? json(
              {
                type: 'https://openllmproxy.dev/problems/reauthentication_required',
                status: 428,
                title: 'Verify your identity again'
              },
              428
            )
          : json({ id: 'new-consent' });
      }
      return json({ items: [] });
    },
    ['read', 'keys', 'self']
  );
  const { target } = mountWithState(DelegationConsent, {});
  await eventually(() =>
    expect(
      target.querySelector('#delegation-agent option[value="agent"]')
    ).not.toBeNull()
  );
  expect(target.querySelector('input[type=password]')).toBeNull();
  setFieldValue(
    target.querySelector<HTMLSelectElement>('#delegation-agent')!,
    'agent'
  );
  setFieldValue(
    target.querySelector<HTMLInputElement>(
      'input[placeholder="route-one, route-two"]'
    )!,
    'example-route'
  );
  clickButton(target, 'Confirm agent access');
  await eventually(() =>
    expect(target.querySelector('[role=alert]')?.textContent).toContain(
      'Verify your identity again'
    )
  );
  expect(findButton(target, 'Verify with linked identity')?.disabled).toBe(
    false
  );
  const password = target.querySelector<HTMLInputElement>(
    'input[type=password]'
  );
  expect(password).not.toBeNull();
  setFieldValue(password!, 'example-password');
  clickButton(target, 'Confirm agent access');
  await eventually(() => expect(writes).toHaveBeenCalledTimes(3));
  expect(writes.mock.calls[1]).toEqual([
    '/api/v1/profile/reauthenticate',
    {
      current_password: 'example-password',
      purpose: 'agent_delegation',
      resource_id: 'consumer'
    }
  ]);
  expect(writes.mock.calls[2]).toEqual(writes.mock.calls[0]);
});
