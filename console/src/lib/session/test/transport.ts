import { expect, vi } from 'vitest';
import type { ManagementOperation } from '#lib/management/requirements.js';
import { authLifecycle } from '#lib/session/lifecycle.js';

export function serve(
  handler: (request: Request) => Response | Promise<Response>,
  operations: readonly ManagementOperation[] = []
) {
  authLifecycle.establishSession({
    user: {
      id: 'owner',
      email: 'owner@example.test',
      display_name: 'Owner',
      role: 'owner',
      access_scope: 'global',
      operations
    },
    csrf_token: 'fixture-csrf'
  });
  vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) =>
    handler(
      input instanceof Request
        ? input
        : new Request(
            new URL(String(input), typeof window !== 'undefined' ? window.location.origin : 'http://localhost'),
            init
          )
    )
  );
}

export function json<T>(body: T, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

export function route(request: Request, method: string, path: string) {
  expect(request.method).toBe(method);
  expect(new URL(request.url).pathname).toBe(path);
  expect(request.headers.get('Accept')).toBe('application/json');
  if (method !== 'GET') expect(request.headers.get('X-CSRF-Token')).toBe('fixture-csrf');
}

type Reply = ((request: Request, params: string[]) => unknown) | object | null;

function matches(pattern: string, path: string): string[] | null {
  const expected = pattern.split('/');
  const actual = path.split('/');
  if (expected.length !== actual.length) return null;
  const params = expected.flatMap((segment, index) => (segment === '*' ? [actual[index]] : []));
  return expected.every((segment, index) => segment === '*' || segment === actual[index]) ? params : null;
}

export function routes(table: Readonly<Record<string, Reply>>) {
  const entries = Object.entries(table).map(([key, reply]) => {
    const [method, path] = key.includes(' ') ? key.split(' ') : [undefined, key];
    return { method, path, reply };
  });
  return async (request: Request): Promise<Response> => {
    const path = new URL(request.url).pathname;
    for (const entry of entries) {
      if (entry.method && entry.method !== request.method) continue;
      const params = matches(entry.path, path);
      if (!params) continue;
      const reply = typeof entry.reply === 'function' ? await entry.reply(request, params) : entry.reply;
      if (reply === undefined) return new Response(null, { status: 204 });
      return reply instanceof Response ? reply : json(reply);
    }
    return request.method === 'GET' ? json({ items: [] }) : problem(501, `Unexpected ${request.method} ${path}`);
  };
}

export function problem(status: number, title: string, type?: string) {
  return json({ title, status, ...(type ? { type } : {}) }, status);
}

export function validationProblem(
  fields: Readonly<Record<string, string>>,
  detail = 'Validation failed',
  status = 422
) {
  return json(
    {
      title: 'Refused',
      status,
      detail,
      errors: Object.fromEntries(
        Object.entries(fields).map(([field, message]) => [field, [{ code: 'validation_failed', message }]])
      )
    },
    status
  );
}

export const managerMembership = {
  'GET /api/v1/project-memberships': { items: [{ id: 'project', name: 'Project', role: 'manager' }] }
};
