import type { Middleware } from 'openapi-fetch';
import { createManagementClient } from '#lib/management/transport.js';
import { authLifecycle, type AuthenticationLifecycle } from '#lib/session/lifecycle.js';

/**
 * The transport hook that ties API requests to the authentication lifecycle:
 * mutations wait for a fresh session and carry the CSRF token, every request
 * is bound to the current principal's abort signal, and a 401 (or a rotated
 * CSRF header) on the response feeds back into the lifecycle.
 */
function createAuthMiddleware(lifecycle: AuthenticationLifecycle): Middleware {
  return {
    async onRequest({ request }) {
      return lifecycle.prepareRequest(request);
    },
    onResponse({ request, response, options }) {
      return lifecycle.handleResponse(request, response, options.fetch);
    }
  };
}

export const apiClient = createManagementClient({
  origin: globalThis.location?.origin ?? 'http://127.0.0.1',
  fetch: (request) => globalThis.fetch(request),
  authentication: createAuthMiddleware(authLifecycle)
});
