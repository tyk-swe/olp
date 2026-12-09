import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, unwrapPage, type CursorPage } from '#lib/management/http.js';
import { ROUTE_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectAll } from '#lib/management/pagination.js';

export type ActiveRoute = components['schemas']['RouteDetailResponse'];
export type Catalog = components['schemas']['ModelCatalogResponse'];

export async function listCatalog(signal?: AbortSignal): Promise<Catalog> {
  return unwrap(await apiClient.GET('/api/v1/catalog', { signal }));
}

export async function getPublicCatalog(projectId: string, signal?: AbortSignal): Promise<Catalog> {
  return unwrap(
    await apiClient.GET('/api/v1/catalog/public/{project_id}', { params: { path: { project_id: projectId } }, signal })
  );
}

export const listRoutes = (signal?: AbortSignal): Promise<ActiveRoute[]> =>
  collectAll((query) => apiClient.GET('/api/v1/routes', { params: { query }, signal }));

export async function listRoutePage(
  cursor?: string,
  signal?: AbortSignal,
  limit = ROUTE_PAGE_SIZE
): Promise<CursorPage<ActiveRoute>> {
  return unwrapPage(await apiClient.GET('/api/v1/routes', { params: { query: { limit, cursor } }, signal }));
}

export const listOperationDialects = async (signal?: AbortSignal) =>
  unwrap(await apiClient.GET('/api/v1/operation-dialects', { signal }));
