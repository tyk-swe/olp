import { json } from '#lib/session/test/transport.js';

export function invalidRequest(fields: Record<string, string>, detail?: string) {
  return json(
    {
      title: 'Invalid request',
      status: 422,
      ...(detail ? { detail } : {}),
      errors: Object.fromEntries(
        Object.entries(fields).map(([field, message]) => [field, [{ code: 'invalid', message }]])
      )
    },
    422
  );
}
