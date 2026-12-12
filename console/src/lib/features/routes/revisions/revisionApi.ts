import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, unwrapPage, createHeaders, type CursorPage } from '#lib/management/http.js';
import { ROUTE_REVISION_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectCursorPages } from '#lib/management/pagination.js';

import type { RouteDraft } from '#lib/features/routes/api.js';

type Schemas = components['schemas'];
export type RouteRevision = Schemas['RouteRevisionResponse'];
export type RouteRevisionDiff = Schemas['RouteRevisionDiffResponse'];
export type RouteDetail = Schemas['RouteDetailResponse'];
export async function getRoute(routeId: string, signal?: AbortSignal): Promise<RouteDetail> {
  return unwrap(await apiClient.GET('/api/v1/routes/{route_id}', { params: { path: { route_id: routeId } }, signal }));
}

export async function listRouteRevisions(routeId: string, signal?: AbortSignal): Promise<RouteRevision[]> {
  return collectCursorPages((cursor) => listRouteRevisionPage(routeId, cursor, signal));
}

async function listRouteRevisionPage(
  routeId: string,
  cursor?: string,
  signal?: AbortSignal
): Promise<CursorPage<RouteRevision>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/routes/{route_id}/revisions', {
      params: { path: { route_id: routeId }, query: { cursor, limit: ROUTE_REVISION_PAGE_SIZE } },
      signal
    })
  );
}

export async function diffRouteRevisions(
  routeId: string,
  from: string,
  to: string,
  signal?: AbortSignal
): Promise<RouteRevisionDiff> {
  return unwrap(
    await apiClient.GET('/api/v1/routes/{route_id}/revisions/diff', {
      params: { path: { route_id: routeId }, query: { from, to } },
      signal
    })
  );
}

export async function restoreRouteRevision(
  routeId: string,
  revisionId: string,
  requestId: string
): Promise<RouteDraft> {
  return unwrap(
    await apiClient.POST('/api/v1/routes/{route_id}/revisions/{revision_id}/restore-as-draft', {
      params: { path: { route_id: routeId, revision_id: revisionId }, header: createHeaders(requestId) }
    })
  );
}
