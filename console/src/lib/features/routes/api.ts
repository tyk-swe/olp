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
export type RouteDraftValidation = Schemas['RouteDraftResponse'];
export type CreateRouteDraftInput = Schemas['CreateRouteDraftRequest'];
export type ReplaceRouteDraftInput = Schemas['ReplaceRouteDraftRequest'];
export type RouteSimulation = Schemas['RouteSimulationResponse'];
export type RouteSimulationInput = Schemas['SimulateRouteRequest'];
export type RouteFixtureReport = Schemas['RouteFixtureReport'];
export type RouteFixturePlan = Schemas['RouteFixturePlan'];
export type RouteActivation = Schemas['RouteActivationResponse'];
export type RouteRetire = Schemas['RouteRetireResponse'];

export async function listRouteDraftPage(cursor?: string, signal?: AbortSignal): Promise<CursorPage<RouteDraft>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/route-drafts', { params: { query: { limit: ROUTE_PAGE_SIZE, cursor } }, signal })
  );
}

export async function getRouteDraft(id: string, signal?: AbortSignal): Promise<RouteDraft> {
  return unwrap(await apiClient.GET('/api/v1/route-drafts/{draft_id}', { params: { path: { draft_id: id } }, signal }));
}

export async function createRouteDraft(input: CreateRouteDraftInput, requestId: string): Promise<RouteDraftValidation> {
  return unwrap(
    await apiClient.POST('/api/v1/route-drafts', { params: { header: createHeaders(requestId) }, body: input })
  );
}

export async function replaceRouteDraft(
  id: string,
  etag: string | undefined,
  input: ReplaceRouteDraftInput
): Promise<RouteDraft> {
  return unwrap(
    await apiClient.PUT('/api/v1/route-drafts/{draft_id}', {
      params: { path: { draft_id: id }, header: etag ? ifMatch(etag) : {} },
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

export async function simulateRoute(id: string, input: RouteSimulationInput): Promise<RouteSimulation> {
  return unwrap(
    await apiClient.POST('/api/v1/route-drafts/{draft_id}/simulate', {
      params: { path: { draft_id: id } },
      body: input
    })
  );
}

export async function checkRouteFixtures(id: string, file: File): Promise<RouteFixtureReport> {
  const serialized = await file.text();
  return unwrap(
    await apiClient.POST('/api/v1/route-drafts/{draft_id}/check-fixtures', {
      params: { path: { draft_id: id } },
      body: { synthetic: true, fixtures: [] },
      bodySerializer: () => serialized
    })
  );
}

export async function validateRoute(draft: RouteDraft): Promise<RouteDraftValidation> {
  return unwrap(
    await apiClient.POST('/api/v1/route-drafts/{draft_id}/validate', {
      params: { path: { draft_id: draft.id }, header: ifMatch(draft.etag) }
    })
  );
}

export async function activateRoute(
  draft: Pick<RouteDraft, 'id' | 'etag'>,
  requestId: string
): Promise<RouteActivation> {
  return unwrap(
    await apiClient.POST('/api/v1/route-drafts/{draft_id}/activate', {
      params: { path: { draft_id: draft.id }, header: mutationHeaders(draft.etag, requestId) }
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
