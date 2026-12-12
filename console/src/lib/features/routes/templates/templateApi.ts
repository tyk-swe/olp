import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { ensureOk, unwrap, createHeaders, ifMatch, mutationHeaders } from '#lib/management/http.js';
import { collectAll } from '#lib/management/pagination.js';

type Schemas = components['schemas'];

export type RouteTemplate = Schemas['RouteTemplateResponse'];
export type TemplateInput = Schemas['RouteTemplateRequest'];
export const listTemplates = (signal?: AbortSignal) =>
  collectAll((query) => apiClient.GET('/api/v1/route-templates', { params: { query }, signal }));
export const getTemplate = async (id: string, signal?: AbortSignal) =>
  unwrap(
    await apiClient.GET('/api/v1/route-templates/{template_id}', { params: { path: { template_id: id } }, signal })
  );
export async function saveTemplate(current: RouteTemplate | null, body: TemplateInput, requestId: string) {
  if (!current)
    return unwrap(
      await apiClient.POST('/api/v1/route-templates', { body, params: { header: createHeaders(requestId) } })
    );
  return unwrap(
    await apiClient.PUT('/api/v1/route-templates/{template_id}', {
      body,
      params: { path: { template_id: current.id }, header: ifMatch(current.etag) }
    })
  );
}
export const deleteTemplate = async (value: RouteTemplate) =>
  ensureOk(
    await apiClient.DELETE('/api/v1/route-templates/{template_id}', {
      params: { path: { template_id: value.id }, header: ifMatch(value.etag) }
    })
  );
export const applyTemplate = async (value: Pick<RouteTemplate, 'id' | 'etag'>, requestId: string) =>
  unwrap(
    await apiClient.POST('/api/v1/route-templates/{template_id}/apply', {
      params: { path: { template_id: value.id }, header: mutationHeaders(value.etag, requestId) }
    })
  );
