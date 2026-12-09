import type { AuthenticatedSession } from '../state';

export function authenticatedSession(
  user: Partial<AuthenticatedSession['user']> = {},
  session: Partial<Omit<AuthenticatedSession, 'user'>> = {}
): AuthenticatedSession {
  return {
    user: {
      id: 'alice',
      email: 'alice@example.test',
      display_name: 'Alice',
      role: 'operator',
      access_scope: 'global',
      operations: [],
      ...user
    },
    csrf_token: 'alice-csrf',
    session_id: 'alice-session',
    ...session
  };
}
