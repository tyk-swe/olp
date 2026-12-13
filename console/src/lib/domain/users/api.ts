import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrapPage, type CursorPage } from '#lib/management/http.js';
import { collectAll } from '#lib/management/pagination.js';

export type User = components['schemas']['UserDetailResponse'];

export async function listUserPage(cursor?: string, signal?: AbortSignal, limit = 50): Promise<CursorPage<User>> {
  return unwrapPage(await apiClient.GET('/api/v1/users', { params: { query: { limit, cursor } }, signal }));
}

export const listUsers = (signal?: AbortSignal): Promise<User[]> =>
  collectAll((query) => apiClient.GET('/api/v1/users', { params: { query }, signal }));

const root = ['users'] as const;
const sessionsRoot = [...root, 'sessions'] as const;

export const userKeys = {
  root,
  page: (cursor?: string) => [...root, 'page', cursor ?? 'first'] as const,
  roster: [...root, 'roster'] as const,
  sessionsRoot,
  sessions: (userId: string, cursor?: string) => [...sessionsRoot, userId, cursor ?? 'first'] as const
};
