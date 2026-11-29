import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, unwrapPage, type CursorPage } from '#lib/management/http.js';
import { COLLECTION_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectCursorPages } from '#lib/management/pagination.js';

export type ApiKey = components['schemas']['ApiKeyDetailResponse'];

export async function listApiKeys(signal?: AbortSignal): Promise<ApiKey[]> {
  return collectCursorPages((cursor) =>
    listApiKeyPage(cursor, signal, undefined, COLLECTION_PAGE_SIZE)
  );
}

export async function listApiKeyPage(
  cursor?: string,
  signal?: AbortSignal,
  createdBy?: string,
  limit = 50
): Promise<CursorPage<ApiKey>> {
  const response = await apiClient.GET('/api/v1/api-keys', {
    params: { query: { limit, cursor, created_by: createdBy } },
    signal
  });
  return unwrapPage(response);
}

export async function getApiKey(
  apiKeyId: string,
  signal?: AbortSignal
): Promise<ApiKey> {
  const response = await apiClient.GET('/api/v1/api-keys/{api_key_id}', {
    params: { path: { api_key_id: apiKeyId } },
    signal
  });
  return unwrap(response);
}
