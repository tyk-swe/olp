import { describe, expect, it } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import * as api from './executablesApi';

describe('MCP executable HTTP contracts', () => {
  const native: api.MCPExecutablePermission = {
    name: 'fixture-mcp',
    digest: 'fedcba9876543210',
    permitted: false,
    size_bytes: 4
  };

  it('lists, reviews, permits and revokes native MCP executables', async () => {
    const controller = new AbortController();
    serve((request) => {
      route(request, 'GET', '/api/v1/mcp-executables');
      return json({ enabled: true, items: [native] });
    });
    expect(await api.listMCPExecutables(controller.signal)).toEqual({
      enabled: true,
      items: [native]
    });

    serve((request) => {
      route(request, 'POST', `/api/v1/mcp-executables/${native.name}/review`);
      expect(request.body).toBeNull();
      return json(native);
    });
    expect(await api.reviewMCPExecutable(native.name)).toEqual(native);

    serve(async (request) => {
      route(request, 'POST', `/api/v1/mcp-executables/${native.name}/permit`);
      expect(await request.json()).toEqual({
        digest: native.digest,
        acknowledge_risk: true
      });
      return json({ ...native, permitted: true });
    });
    expect((await api.permitMCPExecutable(native)).permitted).toBe(true);

    serve((request) => {
      route(
        request,
        'DELETE',
        `/api/v1/mcp-executables/${native.name}/permissions/${native.digest}`
      );
      return new Response(null, { status: 204 });
    });
    await expect(api.revokeMCPExecutable(native)).resolves.toBeUndefined();

    serve(() => json({ status: 428, title: 'Authenticate again' }, 428));
    const error = await api
      .permitMCPExecutable(native)
      .catch((cause: unknown) => cause);
    expect(api.needsReauthentication(error)).toBe(true);
    expect(api.needsReauthentication(new Error('offline'))).toBe(false);
  });
});
