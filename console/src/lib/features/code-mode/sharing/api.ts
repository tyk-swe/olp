import { createHeaders, unwrap } from '#lib/management/http.js';
import { collectAll } from '#lib/management/pagination.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';

export type Share = components['schemas']['CodePluginShare'];
export type Offer = components['schemas']['CodePluginOffer'];

export function listShares(project_id: string, signal: AbortSignal) {
  return collectAll((query) =>
    apiClient.GET('/api/v1/code/plugin-shares', { params: { query: { ...query, project_id } }, signal })
  );
}

export async function offerShare(body: Offer, requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/code/plugin-shares', { params: { header: createHeaders(requestId) }, body })
  );
}

export type Decision = { id: string; kind: 'approve' | 'revoke' };

export async function decideShare({ id, kind }: Decision, requestId: string) {
  return unwrap(
    await apiClient.POST(`/api/v1/code/plugin-shares/{id}/${kind}`, {
      params: { path: { id }, header: createHeaders(requestId) }
    })
  );
}
