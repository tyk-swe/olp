import { reauthenticateWithPassword } from './reauthentication';
import { afterEach, expect, it, vi } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';

vi.mock('#lib/session/mfaPrompt.svelte.js', () => ({ confirmMFA: vi.fn() }));
afterEach(() => {
  vi.resetAllMocks();
});

it('binds password verification to the agent delegation key', async () => {
  serve(async (request) => {
    route(request, 'POST', '/api/v1/profile/reauthenticate');
    expect(await request.json()).toEqual({
      current_password: 'example-password',
      purpose: 'agent_delegation',
      resource_id: 'key'
    });
    return new Response(null, { status: 204 });
  });
  await expect(reauthenticateWithPassword('example-password', 'agent_delegation', 'key')).resolves.toBeUndefined();
});

it('does not treat a rejected password as fresh authentication', async () => {
  serve(() => json({ title: 'Invalid password', status: 401 }, 401));
  await expect(reauthenticateWithPassword('wrong', 'agent_delegation', 'key')).rejects.toMatchObject({
    problem: { status: 401 }
  });
});
