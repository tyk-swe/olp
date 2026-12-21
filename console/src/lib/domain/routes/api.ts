import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, unwrapPage, type CursorPage } from '#lib/management/http.js';
import { ROUTE_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectAll } from '#lib/management/pagination.js';
import { queryOptions } from '@tanstack/svelte-query';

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

const root = ['routes'] as const;
const lists = [...root, 'lists'] as const;
const details = [...lists, 'detail'] as const;

export const routeKeys = {
  dialects: () => ['operation-dialects'] as const,
  lists,
  all: () => [...lists, 'all'] as const,
  page: (cursor?: string) => [...lists, 'page', cursor ?? 'first'] as const,
  draftPage: (cursor?: string) => [...lists, 'drafts', cursor ?? 'first'] as const,
  details,
  detail: (id: string) => [...details, id] as const,
  draft: (id: string) => [...root, 'draft', id] as const,
  revisions: (routeId: string) => [...root, 'revisions', routeId] as const,
  policy: <Scope extends string>(scope: Scope, id: string, etag: string) => ['routing-policy', scope, id, etag] as const
};

const catalogRoot = ['model-catalog'] as const;

export const catalogKeys = {
  root: catalogRoot,
  publicCatalog: (projectId?: string) => {
    if (!projectId) return catalogRoot;
    return [...catalogRoot, 'public', projectId] as const;
  },
  exposure: (id: string) => [...catalogRoot, 'exposure', id] as const
};

export function selectActiveRoutes(routes: ActiveRoute[]): ActiveRoute[] {
  return routes.filter((route) => route.state === 'active');
}

export const routeQueries = {
  catalog: (projectId?: string) =>
    queryOptions({
      queryKey: catalogKeys.publicCatalog(projectId),
      queryFn: ({ signal }) => (projectId ? getPublicCatalog(projectId, signal) : listCatalog(signal))
    }),
  all: () => queryOptions({ queryKey: routeKeys.all(), queryFn: ({ signal }) => listRoutes(signal) }),
  dialects: () =>
    queryOptions({
      queryKey: routeKeys.dialects(),
      staleTime: Infinity,
      gcTime: Infinity,
      queryFn: ({ signal }) => listOperationDialects(signal)
    })
};
