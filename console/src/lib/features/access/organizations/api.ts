import { apiClient } from '#lib/session/client.js';
import { ensureOk, unwrap, createHeaders, ifMatch } from '#lib/management/http.js';
import { collectAll } from '#lib/management/pagination.js';
import type { components } from '#lib/management/schema.js';

export async function createOrganization(name: string, requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/organizations', { params: { header: createHeaders(requestId) }, body: { name } })
  );
}
export async function renameOrganization(organization_id: string, name: string, etag: string) {
  return unwrap(
    await apiClient.PATCH('/api/v1/organizations/{organization_id}', {
      params: { path: { organization_id }, header: ifMatch(etag) },
      body: { name }
    })
  );
}
export const organizationMembers = (organization_id: string, signal?: AbortSignal) =>
  collectAll((query) =>
    apiClient.GET('/api/v1/organizations/{organization_id}/members', {
      params: { path: { organization_id }, query },
      signal
    })
  );
export async function putOrganizationMember(
  organization_id: string,
  user_id: string,
  role: components['schemas']['PutProjectMemberRequest']['role'],
  etag: string
) {
  ensureOk(
    await apiClient.PUT('/api/v1/organizations/{organization_id}/members/{user_id}', {
      params: { path: { organization_id, user_id }, header: ifMatch(etag) },
      body: { role }
    })
  );
}
export async function removeOrganizationMember(organization_id: string, user_id: string, etag: string) {
  ensureOk(
    await apiClient.DELETE('/api/v1/organizations/{organization_id}/members/{user_id}', {
      params: { path: { organization_id, user_id }, header: ifMatch(etag) }
    })
  );
}
export const organizationProjects = (organization_id: string, signal?: AbortSignal) =>
  collectAll((query) =>
    apiClient.GET('/api/v1/organizations/{organization_id}/projects', {
      params: { path: { organization_id }, query },
      signal
    })
  );
export async function createOrganizationProject(organization_id: string, name: string, requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/organizations/{organization_id}/projects', {
      params: { path: { organization_id }, header: createHeaders(requestId) },
      body: { name }
    })
  );
}
export const projectMembers = (organization_id: string, project_id: string, signal?: AbortSignal) =>
  collectAll((query) =>
    apiClient.GET('/api/v1/organizations/{organization_id}/projects/{project_id}/members', {
      params: { path: { organization_id, project_id }, query },
      signal
    })
  );
export async function putProjectMember(
  organization_id: string,
  project_id: string,
  user_id: string,
  role: components['schemas']['PutProjectMemberRequest']['role'],
  etag: string
) {
  return unwrap(
    await apiClient.PUT('/api/v1/organizations/{organization_id}/projects/{project_id}/members/{user_id}', {
      params: { path: { organization_id, project_id, user_id }, header: ifMatch(etag) },
      body: { role }
    })
  );
}
export async function removeProjectMember(organization_id: string, project_id: string, user_id: string, etag: string) {
  ensureOk(
    await apiClient.DELETE('/api/v1/organizations/{organization_id}/projects/{project_id}/members/{user_id}', {
      params: { path: { organization_id, project_id, user_id }, header: ifMatch(etag) }
    })
  );
}

export async function renameProject(organization_id: string, project_id: string, name: string, etag: string) {
  return unwrap(
    await apiClient.PATCH('/api/v1/organizations/{organization_id}/projects/{project_id}', {
      params: { path: { organization_id, project_id }, header: ifMatch(etag) },
      body: { name }
    })
  );
}

export async function putOrganizationKeyGuardrailsPolicy(
  organization_id: string,
  etag: string,
  policy: components['schemas']['KeyGuardrailsPolicy'] | null
) {
  return unwrap(
    await apiClient.PUT('/api/v1/organizations/{organization_id}/key-guardrails-policy', {
      params: { path: { organization_id }, header: ifMatch(etag) },
      body: { policy }
    })
  );
}
