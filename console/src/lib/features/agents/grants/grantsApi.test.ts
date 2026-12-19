import { expect, it } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import * as api from './grantsApi.js';

it('rejects invalid links in grant completion and poll responses', async () => {
  serve(() => json({ state: 'pending', authorization_url: '/authorize' }));
  await expect(api.completeMCPGrant('enrollment-a', 'code', 'state')).rejects.toMatchObject({
    problem: { status: 502 }
  });

  serve(() => json({ state: 'pending', device: { verification_url: 'ftp://identity.example.test/device' } }));
  await expect(api.pollMCPGrant('enrollment-a')).rejects.toMatchObject({ problem: { status: 502 } });
});
