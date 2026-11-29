import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrapPage, type CursorPage } from '#lib/management/http.js';
import { COLLECTION_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectCursorPages } from '#lib/management/pagination.js';

export type User = components['schemas']['UserDetailResponse'];

export async function listUserPage(
  cursor?: string,
  signal?: AbortSignal,
  limit = 50
): Promise<CursorPage<User>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/users', {
      params: { query: { limit, cursor } },
      signal
    })
  );
}

export async function listUsers(signal?: AbortSignal): Promise<User[]> {
  return collectCursorPages((cursor) =>
    listUserPage(cursor, signal, COLLECTION_PAGE_SIZE)
  );
}
