import { unwrap, unwrapPage, type CursorPage } from '#lib/management/http.js';
import { collectAll } from '#lib/management/pagination.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import type { EntitySourceParams } from '#lib/components/entityOptions.js';
import { namedOptions } from '#lib/domain/entityQuery.js';
import { queryOptions } from '@tanstack/svelte-query';

type Schemas = components['schemas'];

export type Project = Schemas['ProjectDetailResponse'];
export type ProjectMember = Schemas['ProjectMemberResponse'];
export type ProjectMembership = Schemas['ProjectMembershipItem'];
export type ProjectRouteGroups = Schemas['ProjectRouteGroups'];
export type ProjectLimitTemplates = Schemas['ProjectLimitTemplates'];
export type ProjectEndUser = Schemas['ProjectEndUser'];
export type ProjectEndUserUpsertRequest = Schemas['ProjectEndUserUpsertRequest'];
export type ProjectEndUserPutRequest = Schemas['ProjectEndUserPutRequest'];
export type SelfServiceKeysPolicy = Schemas['SelfServiceKeysPolicy'];
export type ProjectSelfServiceKeysPolicy = Schemas['ProjectSelfServiceKeysPolicy'];

export async function getProjectSelfServiceKeysPolicy(
  projectId: string,
  signal?: AbortSignal
): Promise<ProjectSelfServiceKeysPolicy> {
  return unwrap(
    await apiClient.GET('/api/v1/projects/{project_id}/self-service-keys-policy', {
      params: { path: { project_id: projectId } },
      signal
    })
  );
}

export async function getProjectRouteGroups(projectId: string, signal?: AbortSignal): Promise<ProjectRouteGroups> {
  return unwrap(
    await apiClient.GET('/api/v1/projects/{project_id}/route-groups', {
      params: { path: { project_id: projectId } },
      signal
    })
  );
}

export async function getProjectLimitTemplates(
  projectId: string,
  signal?: AbortSignal
): Promise<ProjectLimitTemplates> {
  return unwrap(
    await apiClient.GET('/api/v1/projects/{project_id}/limit-templates', {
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

export type ProjectEndUserFilter = {
  cursor?: string;
  limit?: number;
  q?: string;
  limitTemplate?: string;
  blocked?: boolean;
};

export async function listProjectEndUserPage(
  projectId: string,
  filter: ProjectEndUserFilter = {},
  signal?: AbortSignal
): Promise<CursorPage<ProjectEndUser>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/projects/{project_id}/end-users', {
      params: {
        path: { project_id: projectId },
        query: {
          limit: filter.limit ?? 50,
          cursor: filter.cursor || undefined,
          q: filter.q?.trim() || undefined,
          limit_template: filter.limitTemplate?.trim() || undefined,
          blocked: filter.blocked
        }
      },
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

const root = ['projects'] as const;
const membersRoot = [...root, 'members'] as const;
const endUsersRoot = [...root, 'end-users'] as const;

export const projectKeys = {
  root,
  all: [...root, 'all'] as const,
  detail: (projectId: string) => [...root, 'detail', projectId] as const,
  membersRoot,
  members: (projectId: string, cursor?: string) => [...membersRoot, projectId, cursor ?? ''] as const,
  allMembers: (projectId: string) => [...membersRoot, projectId, 'all'] as const,
  memberships: [...root, 'memberships'] as const,
  endUsersRoot,
  endUsers: (projectId: string, filterKey = '') => [...endUsersRoot, projectId, filterKey] as const,
  attributionPolicy: (projectId: string) => [...root, 'attribution-policy', projectId] as const,
  attributionBudgets: (projectId: string) => [...root, 'attribution-budgets', projectId] as const,
  endUserPolicy: (projectId: string) => [...root, 'end-user-policy', projectId] as const,
  selfServiceKeysPolicy: (projectId: string) => [...root, 'self-service-keys-policy', projectId] as const,
  routeGroups: (projectId: string) => [...root, 'route-groups', projectId] as const,
  limitTemplates: (projectId: string) => [...root, 'limit-templates', projectId] as const,
  publication: (projectId: string) => ['model-catalog', 'publication', projectId] as const
};

export const projectQueries = {
  selfServiceKeysPolicy: (projectId: string) =>
    queryOptions({
      queryKey: projectKeys.selfServiceKeysPolicy(projectId),
      queryFn: ({ signal }) => getProjectSelfServiceKeysPolicy(projectId, signal)
    }),
  routeGroups: (projectId: string) =>
    queryOptions({
      queryKey: projectKeys.routeGroups(projectId),
      queryFn: ({ signal }) => getProjectRouteGroups(projectId, signal)
    }),
  all: () => queryOptions({ queryKey: projectKeys.all, queryFn: ({ signal }) => listProjects(signal) }),
  memberships: () =>
    queryOptions({
      queryKey: projectKeys.memberships,
      queryFn: ({ signal }) => listProjectMemberships(signal),
      staleTime: 0,
      gcTime: 0
    }),
  allMembers: (projectId: string) =>
    queryOptions({
      queryKey: projectKeys.allMembers(projectId),
      queryFn: ({ signal }) => listAllProjectMembers(projectId, signal)
    })
};

export const projectOptions = (params?: EntitySourceParams) =>
  namedOptions(projectQueries.memberships, 'GET /api/v1/project-memberships', params);
