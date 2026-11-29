import { unwrap, unwrapPage } from '#lib/management/http.js';
import type { CursorPage } from '#lib/management/http.js';
import { COLLECTION_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectCursorPages } from '#lib/management/pagination.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';

type Schemas = components['schemas'];

export type Project = Schemas['ProjectDetailResponse'];
export type ProjectMember = Schemas['ProjectMemberResponse'];
export type ProjectMembership = Schemas['ProjectMembershipItem'];
export type ProjectRouteGroups = Schemas['ProjectRouteGroups'];

export async function getProjectRouteGroups(
  projectId: string,
  signal?: AbortSignal
): Promise<ProjectRouteGroups> {
  return unwrap(
    await apiClient.GET('/api/v1/projects/{project_id}/route-groups', {
      params: { path: { project_id: projectId } },
      signal
    })
  );
}

async function listProjectPage(
  cursor?: string,
  signal?: AbortSignal
): Promise<CursorPage<Project>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/projects', {
      params: { query: { limit: COLLECTION_PAGE_SIZE, cursor } },
      signal
    })
  );
}

export async function listProjects(signal?: AbortSignal): Promise<Project[]> {
  return collectCursorPages((cursor) => listProjectPage(cursor, signal));
}

export async function listProjectMemberships(
  signal?: AbortSignal
): Promise<ProjectMembership[]> {
  return unwrap(
    await apiClient.GET('/api/v1/project-memberships', {
      signal
    })
  ).items;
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

export async function listAllProjectMembers(
  projectId: string,
  signal?: AbortSignal
): Promise<ProjectMember[]> {
  return collectCursorPages((cursor) =>
    listProjectMemberPage(projectId, cursor, signal, COLLECTION_PAGE_SIZE)
  );
}
