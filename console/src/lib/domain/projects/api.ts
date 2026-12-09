import { unwrap, unwrapPage } from '#lib/management/http.js';
import type { CursorPage } from '#lib/management/http.js';
import { collectAll } from '#lib/management/pagination.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';

type Schemas = components['schemas'];

export type Project = Schemas['ProjectDetailResponse'];
export type ProjectMember = Schemas['ProjectMemberResponse'];
export type ProjectMembership = Schemas['ProjectMembershipItem'];
export type ProjectRouteGroups = Schemas['ProjectRouteGroups'];

export async function getProjectRouteGroups(projectId: string, signal?: AbortSignal): Promise<ProjectRouteGroups> {
  return unwrap(
    await apiClient.GET('/api/v1/projects/{project_id}/route-groups', {
      params: { path: { project_id: projectId } },
      signal
    })
  );
}

export const listProjects = (signal?: AbortSignal): Promise<Project[]> =>
  collectAll((query) => apiClient.GET('/api/v1/projects', { params: { query }, signal }));

export async function listProjectMemberships(signal?: AbortSignal): Promise<ProjectMembership[]> {
  return unwrap(await apiClient.GET('/api/v1/project-memberships', { signal })).items;
}

export async function listProjectMemberPage(
  projectId: string,
  cursor?: string,
  signal?: AbortSignal,
  limit = 50
): Promise<CursorPage<ProjectMember>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/projects/{project_id}/members', {
      params: { path: { project_id: projectId }, query: { limit, cursor } },
      signal
    })
  );
}

export const listAllProjectMembers = (projectId: string, signal?: AbortSignal): Promise<ProjectMember[]> =>
  collectAll((query) =>
    apiClient.GET('/api/v1/projects/{project_id}/members', {
      params: { path: { project_id: projectId }, query },
      signal
    })
  );
