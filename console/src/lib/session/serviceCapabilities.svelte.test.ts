import { describe, expect, it, vi } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountState } from '#test/mount.js';
import { useServiceCapabilities } from './serviceCapabilities.svelte';

function capabilities() {
  return mountState(() => useServiceCapabilities()).value;
}

describe('service capabilities', () => {
  it('keeps capabilities unavailable until the server responds', async () => {
    const response = Promise.withResolvers<Response>();
    serve((request) => {
      route(request, 'GET', '/api/v1/auth/capabilities');
      return response.promise;
    });
    const state = capabilities();

    expect(state.pending).toBe(true);
    expect(state.localLoginEnabled).toBe(false);
    expect(state.limitsEnforced).toBe(false);
    expect(state.agentsActive).toBe(false);
    expect(state.codeModeActive).toBe(false);
    response.resolve(json({ local_login_enabled: true, oidc_login_enabled: false }));
    await eventually(() => expect(state.pending).toBe(false));

    expect(state.localLoginEnabled).toBe(true);
    expect(state.limitsEnforced).toBe(true);
    expect(state.managementNetworkRestricted).toBe(false);
    expect(state.agentsActive).toBe(false);
    expect(state.codeModeActive).toBe(false);
    expect(state.error).toBeNull();
  });

  it('reports active optional modules when capabilities advertise them', async () => {
    serve(() =>
      json({ local_login_enabled: true, oidc_login_enabled: false, agents_active: true, code_mode_active: true })
    );
    const state = capabilities();
    await eventually(() => expect(state.pending).toBe(false));

    expect(state.agentsActive).toBe(true);
    expect(state.codeModeActive).toBe(true);
  });

  it('keeps the last known capabilities when a refresh fails', async () => {
    const response = vi
      .fn(() => json({ title: 'Temporary failure', status: 500 }, 500))
      .mockReturnValueOnce(
        json({
          local_login_enabled: true,
          oidc_login_enabled: false,
          limits_enforced: false,
          payload_capture_active: true
        })
      );
    serve(response);
    const state = capabilities();
    await eventually(() => expect(state.localLoginEnabled).toBe(true));

    const refreshed = await state.retry();

    expect(refreshed.isRefetchError).toBe(true);
    expect(state.error).toBeNull();
    expect(state.localLoginEnabled).toBe(true);
    expect(state.limitsEnforced).toBe(false);
  });
});
