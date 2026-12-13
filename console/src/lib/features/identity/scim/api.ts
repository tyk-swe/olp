import { apiClient } from '#lib/session/client.js';
import { unwrap, ifMatch } from '#lib/management/http.js';
import { collectAll } from '#lib/management/pagination.js';
import type { components } from '#lib/management/schema.js';
export type Group = components['schemas']['SCIMManagedGroup'];
export type Mapping = components['schemas']['SCIMGroupAccess'];
export const listGroups = (signal?: AbortSignal) =>
  collectAll((query) => apiClient.GET('/api/v1/scim/groups', { params: { query }, signal }));
export async function saveMapping(group: Group, mapping: Mapping) {
  return unwrap(
    await apiClient.PUT('/api/v1/scim/groups/{scim_id}/mapping', {
      params: { path: { scim_id: group.id }, header: ifMatch(group.etag) },
      body: { mapping }
    })
  );
}

const root = ['scim'] as const;

export const scimKeys = { root, groups: () => [...root, 'groups'] as const };
