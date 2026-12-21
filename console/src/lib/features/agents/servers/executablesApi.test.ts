import { expect, it } from 'vitest';
import { needsReauthentication } from '#lib/management/http.js';
import { json, problem, route, serve } from '#lib/session/test/transport.js';
import * as api from './executablesApi.js';

it('recognizes only the reauthentication refusal', async () => {
  const native: api.MCPExecutablePermission = {
    name: 'fixture-mcp',
    digest: 'fedcba9876543210',
    permitted: false,
    size_bytes: 4
  };
  serve(async (request) => {
    route(request, 'POST', `/api/v1/mcp-executables/${native.name}/permit`);
    expect(await request.json()).toEqual({ digest: native.digest, acknowledge_risk: true });
    return json({ ...native, permitted: true });
  });
  expect((await api.permitMCPExecutable(native)).permitted).toBe(true);

  serve(() => problem(428, 'Authenticate again'));
  const error = await api.permitMCPExecutable(native).catch((cause: unknown) => cause);
  expect(needsReauthentication(error)).toBe(true);
  expect(needsReauthentication(new Error('offline'))).toBe(false);
});
