import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { ifMatch, unwrap, unwrapPage, type CursorPage } from '#lib/management/http.js';
import { collectAll } from '#lib/management/pagination.js';
import { entityOptions } from '#lib/domain/entityQuery.js';
import { queryOptions } from '@tanstack/svelte-query';

export type User = components['schemas']['UserDetailResponse'];
export type UserPatch = components['schemas']['UpdateUserRoleRequest'];

export async function listUserPage(cursor?: string, signal?: AbortSignal, limit = 50): Promise<CursorPage<User>> {
  return unwrapPage(await apiClient.GET('/api/v1/users', { params: { query: { limit, cursor } }, signal }));
}

export const listUsers = (signal?: AbortSignal): Promise<User[]> =>
  collectAll((query) => apiClient.GET('/api/v1/users', { params: { query }, signal }));

export async function updateUser(user: User, patch: UserPatch): Promise<User> {
  return unwrap(
    await apiClient.PATCH('/api/v1/users/{user_id}', {
      params: { path: { user_id: user.id }, header: ifMatch(user.etag) },
      body: patch
    })
  );
}

const root = ['users'] as const;
const sessionsRoot = [...root, 'sessions'] as const;

export const userKeys = {
  root,
  page: (cursor?: string) => [...root, 'page', cursor ?? 'first'] as const,
  roster: [...root, 'roster'] as const,
  sessionsRoot,
  sessions: (userId: string, cursor?: string) => [...sessionsRoot, userId, cursor ?? 'first'] as const
};

export const userQueries = {
  all: () => queryOptions({ queryKey: userKeys.roster, queryFn: ({ signal }) => listUsers(signal) }),
  page: (cursor?: string) =>
    queryOptions({ queryKey: userKeys.page(cursor), queryFn: ({ signal }) => listUserPage(cursor, signal) })
};

export const personOptions = () =>
  entityOptions(userQueries.all, 'GET /api/v1/users', (user: User) => ({
    value: user.id,
    label: user.display_name || user.email,
    detail: user.active ? user.email : `${user.email}, deactivated`
  }));
