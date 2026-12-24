import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import {
  ensureOk,
  unwrap,
  unwrapPage,
  createHeaders,
  ifMatch,
  mutationHeaders,
  type CursorPage
} from '#lib/management/http.js';
import { ROUTE_PAGE_SIZE } from '#lib/management/pageSizes.js';

type Schemas = components['schemas'];

export type RouteDraft = Schemas['RouteDraftDetailResponse'];
export type CreateRouteDraftInput = Schemas['CreateRouteDraftRequest'];
export type ReplaceRouteDraftInput = Schemas['ReplaceRouteDraftRequest'];
export type RouteActivation = Schemas['RouteActivationResponse'];
export type RouteRetire = Schemas['RouteRetireResponse'];
export type BatchRouteConflictPolicy = Schemas['BatchRouteConflictPolicy'];
export type BatchCreateRoutesInput = Schemas['BatchCreateRoutesRequest'];
export type BatchCreateRoutesResponse = Schemas['BatchCreateRoutesResponse'];
export type BatchSkippedRoute = Schemas['BatchSkippedRoute'];

export async function listRouteDraftPage(cursor?: string, signal?: AbortSignal): Promise<CursorPage<RouteDraft>> {
  const page = unwrapPage(
    await apiClient.GET('/api/v1/route-drafts', { params: { query: { limit: ROUTE_PAGE_SIZE, cursor } }, signal })
  );
  const items = page.items.filter((draft) => draft.state !== 'validated' || !draft.based_on_revision_id);
  if (!items.length && page.nextCursor) return listRouteDraftPage(page.nextCursor, signal);
  return { items, nextCursor: page.nextCursor };
}

export async function getRouteDraft(id: string, signal?: AbortSignal): Promise<RouteDraft> {
  return unwrap(await apiClient.GET('/api/v1/route-drafts/{draft_id}', { params: { path: { draft_id: id } }, signal }));
}

export async function createRoute(input: CreateRouteDraftInput, requestId: string) {
  return unwrap(await apiClient.POST('/api/v1/routes', { params: { header: createHeaders(requestId) }, body: input }));
}

export async function createRoutesBatch(
  input: BatchCreateRoutesInput,
  requestId: string
): Promise<BatchCreateRoutesResponse> {
  return unwrap(
    await apiClient.POST('/api/v1/routes/batch', { params: { header: createHeaders(requestId) }, body: input })
  );
}

export async function updateRoute(
  { id, etag, input }: { id: string; etag: string; input: Schemas['UpdatePublishedRouteRequest'] },
  requestId: string
) {
  return unwrap(
    await apiClient.PUT('/api/v1/routes/{route_id}', {
      params: { path: { route_id: id }, header: mutationHeaders(etag, requestId) },
      body: input
    })
  );
}

export async function deleteRouteDraft(id: string, etag: string): Promise<void> {
  const response = await apiClient.DELETE('/api/v1/route-drafts/{draft_id}', {
    params: { path: { draft_id: id }, header: ifMatch(etag) }
  });
  ensureOk(response);
}

export async function activateRoute(
  { id, etag, input }: { id: string; etag?: string; input?: ReplaceRouteDraftInput },
  requestId: string
): Promise<RouteActivation> {
  return unwrap(
    await apiClient.POST('/api/v1/route-drafts/{draft_id}/activate', {
      params: { path: { draft_id: id }, header: etag ? mutationHeaders(etag, requestId) : createHeaders(requestId) },
      body: input
    })
  );
}

export async function retireRoute(routeID: string, etag: string, requestId: string): Promise<RouteRetire> {
  return unwrap(
    await apiClient.POST('/api/v1/routes/{route_id}/retire', {
      params: { path: { route_id: routeID }, header: mutationHeaders(etag, requestId) }
    })
  );
}
