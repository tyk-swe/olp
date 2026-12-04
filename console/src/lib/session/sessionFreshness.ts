import { ApiProblem } from '#lib/management/http.js';

export const SESSION_FRESHNESS_MS = 60_000;

export function sessionIsFresh(
  lastValidatedAt: number | undefined,
  hasCsrfToken: boolean
): boolean {
  return (
    hasCsrfToken && Date.now() - (lastValidatedAt ?? 0) <= SESSION_FRESHNESS_MS
  );
}

export function unauthorizedError(error: unknown): boolean {
  return error instanceof ApiProblem && error.problem.status === 401;
}
