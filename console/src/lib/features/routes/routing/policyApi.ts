import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, mutationHeaders } from '#lib/management/http.js';

type Schemas = components['schemas'];

export type RoutingPolicy = Schemas['RoutingPolicy'];
export type RoutingPolicyResource = Schemas['PolicyResponse'];
export type RoutingPolicyScope = 'installation' | 'route-draft' | 'api-key';

export async function getRoutingPolicy(
  scope: RoutingPolicyScope,
  id: string,
  signal?: AbortSignal
): Promise<RoutingPolicyResource> {
  return unwrap(
    await apiClient.GET('/api/v1/routing-policies/{scope}/{id}', { params: { path: { scope, id } }, signal })
  );
}

export async function replaceRoutingPolicy(
  scope: RoutingPolicyScope,
  id: string,
  etag: string,
  body: RoutingPolicy,
  requestId: string
): Promise<RoutingPolicyResource> {
  return unwrap(
    await apiClient.PUT('/api/v1/routing-policies/{scope}/{id}', {
      params: { path: { scope, id }, header: mutationHeaders(etag, requestId) },
      body
    })
  );
}
