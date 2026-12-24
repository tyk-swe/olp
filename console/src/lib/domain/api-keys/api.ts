import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, unwrapPage, type CursorPage } from '#lib/management/http.js';
import { collectAll } from '#lib/management/pagination.js';
import { queryOptions } from '@tanstack/svelte-query';

export type ApiKey = components['schemas']['ApiKeyDetailResponse'];
export type ApiKeyStatusFilter = 'active' | 'paused' | 'expired' | 'revoked';

export type ApiKeyListFilters = { q?: string; status?: ApiKeyStatusFilter; projectId?: string; createdBy?: string };

export const listApiKeys = (signal?: AbortSignal): Promise<ApiKey[]> =>
  collectAll((query) => apiClient.GET('/api/v1/api-keys', { params: { query }, signal }));

export async function listApiKeyPage(
  cursor?: string,
  signal?: AbortSignal,
  filters?: ApiKeyListFilters,
  limit = 50
): Promise<CursorPage<ApiKey>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/api-keys', {
      params: {
        query: {
          limit,
          cursor,
          q: filters?.q,
          status: filters?.status,
          project_id: filters?.projectId,
          created_by: filters?.createdBy
        }
      },
      signal
    })
  );
}

export async function getApiKey(apiKeyId: string, signal?: AbortSignal): Promise<ApiKey> {
  return unwrap(
    await apiClient.GET('/api/v1/api-keys/{api_key_id}', { params: { path: { api_key_id: apiKeyId } }, signal })
  );
}

const root = ['api-keys'] as const;

export const apiKeyKeys = {
  root,
  list: () => [...root, 'list'] as const,
  detail: (id: string) => [...root, 'detail', id] as const,
  page: (cursor?: string, filters?: ApiKeyListFilters) =>
    [
      ...root,
      'page',
      filters?.q ?? '',
      filters?.status ?? 'all',
      filters?.projectId ?? 'all',
      filters?.createdBy ?? 'all',
      cursor ?? 'first'
    ] as const,
  pauseRollout: (id: string) => [...root, 'pause-rollout', id] as const
};

export const apiKeyQueries = {
  all: () => queryOptions({ queryKey: apiKeyKeys.list(), queryFn: ({ signal }) => listApiKeys(signal) })
};
