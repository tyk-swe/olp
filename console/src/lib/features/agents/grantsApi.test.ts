import { describe, expect, it } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import { ApiProblem } from '#lib/management/http.js';
import * as api from './grantsApi';

it('collects mcp-user-grants pages without losing the cursor', async () => {
  serve((request) => {
    route(request, 'GET', '/api/v1/mcp-user-grants');
    const query = new URL(request.url).searchParams;
    expect(query.get('limit')).toBe('200');
    return query.has('cursor')
      ? json({ items: [{ id: 'second' }], next_cursor: null })
      : json({ items: [{ id: 'first' }], next_cursor: 'next-page' });
  });
  expect((await api.listMCPGrants()).map((item) => item.id)).toEqual([
    'first',
    'second'
  ]);
});

describe('personal grant HTTP journey', () => {
  it('binds enrollment, browser and device continuation to their original identities', async () => {
    serve(async (request) => {
      route(request, 'POST', '/api/v1/mcp-servers/server-a/grant-enrollments');
      expect(await request.json()).toEqual({ api_key_id: 'key-a' });
      return json({
        enrollment_id: 'enrollment-a',
        url: '/agents/grants#enrollment-a.token',
        expires_at: 'expires'
      });
    });
    expect((await api.startMCPGrant('server-a', 'key-a')).enrollment_id).toBe(
      'enrollment-a'
    );
    serve(async (request) => {
      route(request, 'POST', '/api/v1/mcp-grant-enrollments/claim');
      expect(await request.json()).toEqual({
        enrollment_id: 'enrollment-a',
        handoff_token: 'token'
      });
      return json({ state: 'pending', enrollment: { id: 'enrollment-a' } });
    });
    expect((await api.claimMCPGrant('enrollment-a', 'token')).state).toBe(
      'pending'
    );
    for (const flow of ['authorization_code', 'device_code'] as const) {
      serve(async (request) => {
        route(
          request,
          'POST',
          '/api/v1/mcp-grant-enrollments/enrollment-a/authorize'
        );
        expect(await request.json()).toEqual({ flow });
        return json({
          state: 'pending',
          authorization_url: `https://identity.example.test/${flow}`
        });
      });
      expect(
        (await api.authorizeMCPGrant('enrollment-a', flow)).authorization_url
      ).toBe(`https://identity.example.test/${flow}`);
    }
    serve(async (request) => {
      route(
        request,
        'POST',
        '/api/v1/mcp-grant-enrollments/enrollment-a/complete'
      );
      expect(await request.json()).toEqual({
        code: 'one-use-code',
        state: 'exact-state'
      });
      return json({ state: 'active' });
    });
    expect(
      (
        await api.completeMCPGrant(
          'enrollment-a',
          'one-use-code',
          'exact-state'
        )
      ).state
    ).toBe('active');
    serve((request) => {
      route(request, 'POST', '/api/v1/mcp-grant-enrollments/enrollment-a/poll');
      expect(request.body).toBeNull();
      return json({ state: 'denied' });
    });
    expect((await api.pollMCPGrant('enrollment-a')).state).toBe('denied');
    serve((request) => {
      route(request, 'DELETE', '/api/v1/mcp-user-grants/grant-a');
      return json({ state: 'revoked' });
    });
    expect(await api.revokeMCPGrant('grant-a')).toEqual({
      state: 'revoked'
    });
  });

  it('rejects invalid links in grant completion and poll responses', async () => {
    serve(() => json({ state: 'pending', authorization_url: '/authorize' }));
    await expect(
      api.completeMCPGrant('enrollment-a', 'code', 'state')
    ).rejects.toMatchObject({ problem: { status: 502 } });

    serve(() =>
      json({
        state: 'pending',
        device: { verification_url: 'ftp://identity.example.test/device' }
      })
    );
    await expect(api.pollMCPGrant('enrollment-a')).rejects.toMatchObject({
      problem: { status: 502 }
    });
  });

  it('propagates one-use, foreign-user and provider refusals instead of returning successful standing', async () => {
    serve(() => json({ status: 409, title: 'Enrollment already used' }, 409));
    await expect(api.claimMCPGrant('used', 'token')).rejects.toMatchObject({
      problem: { status: 409 }
    });
    serve(() =>
      json({ status: 403, title: 'Enrollment belongs to another user' }, 403)
    );
    await expect(
      api.completeMCPGrant('foreign', 'code', 'state')
    ).rejects.toMatchObject({ problem: { status: 403 } });
    serve(() => json({ status: 422, title: 'Authorization refused' }, 422));
    await expect(api.pollMCPGrant('denied')).rejects.toMatchObject({
      problem: { status: 422 }
    });
    await expect(api.revokeMCPGrant('foreign')).rejects.toBeInstanceOf(
      ApiProblem
    );
    await expect(
      api.authorizeMCPGrant('foreign', 'device_code')
    ).rejects.toBeInstanceOf(ApiProblem);
    await expect(api.startMCPGrant('foreign', 'key')).rejects.toBeInstanceOf(
      ApiProblem
    );
  });
});
