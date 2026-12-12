import { expect, it } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import * as api from './grantsApi.js';

it('rejects invalid links in grant completion and poll responses', async () => {
  serve(() => json({ state: 'pending', authorization_url: '/authorize' }));
  await expect(api.completeMCPGrant('enrollment-a', 'code', 'state')).rejects.toMatchObject({
    problem: { status: 502 }
  });

  serve(() => json({ state: 'pending', device: { verification_url: 'ftp://identity.example.test/device' } }));
  await expect(api.pollMCPGrant('enrollment-a')).rejects.toMatchObject({ problem: { status: 502 } });
});

it('binds enrollment starts and authorization continuations to their original identities', async () => {
  const flows: unknown[] = [];
  serve(
    routes({
      'POST /api/v1/mcp-servers/server-a/grant-enrollments': async (request) => {
        expect(await request.json()).toEqual({ api_key_id: 'key-a' });
        return { enrollment_id: 'enrollment-a', url: '/agents/grants#enrollment-a.token', expires_at: 'expires' };
      },
      'POST /api/v1/mcp-grant-enrollments/enrollment-a/authorize': async (request) => {
        flows.push(await request.json());
        return { state: 'pending', authorization_url: 'https://identity.example.test/authorize' };
      }
    })
  );

  expect((await api.startMCPGrant('server-a', 'key-a')).enrollment_id).toBe('enrollment-a');
  await api.authorizeMCPGrant('enrollment-a', 'authorization_code');
  await api.authorizeMCPGrant('enrollment-a', 'device_code');
  expect(flows).toEqual([{ flow: 'authorization_code' }, { flow: 'device_code' }]);
});
