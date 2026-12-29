import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { ensureOk, unwrap, createHeaders, ifMatch, mutationHeaders } from '#lib/management/http.js';
import type {
  Project,
  ProjectEndUser,
  ProjectEndUserPutRequest,
  ProjectEndUserUpsertRequest,
  ProjectMember,
  ProjectMembership
} from '#lib/domain/projects/api.js';

type Schemas = components['schemas'];

export type ProjectRole = ProjectMembership['role'];

export async function getProject(projectId: string, signal?: AbortSignal): Promise<Project> {
  return unwrap(
    await apiClient.GET('/api/v1/projects/{project_id}', { params: { path: { project_id: projectId } }, signal })
  );
}

export async function createProject(name: string, requestId: string): Promise<Project> {
  return unwrap(
    await apiClient.POST('/api/v1/projects', { params: { header: createHeaders(requestId) }, body: { name } })
  );
}

export async function renameProject(project: Project, name: string): Promise<Project> {
  return unwrap(
    await apiClient.PATCH('/api/v1/projects/{project_id}', {
      params: { path: { project_id: project.id }, header: ifMatch(project.etag) },
      body: { name }
    })
  );
}

export async function putProjectMember(project: Project, userId: string, role: ProjectRole): Promise<ProjectMember> {
  return unwrap(
    await apiClient.PUT('/api/v1/projects/{project_id}/members/{user_id}', {
      params: { path: { project_id: project.id, user_id: userId }, header: ifMatch(project.etag) },
      body: { role }
    })
  );
}

export async function removeProjectMember(project: Project, userId: string): Promise<void> {
  ensureOk(
    await apiClient.DELETE('/api/v1/projects/{project_id}/members/{user_id}', {
      params: { path: { project_id: project.id, user_id: userId }, header: ifMatch(project.etag) }
    })
  );
}

type ProjectPolicyPath =
  | '/api/v1/projects/{project_id}/end-user-policy'
  | '/api/v1/projects/{project_id}/self-service-keys-policy'
  | '/api/v1/projects/{project_id}/attribution-policy'
  | '/api/v1/projects/{project_id}/route-groups'
  | '/api/v1/projects/{project_id}/limit-templates'
  | '/api/v1/projects/{project_id}/attribution-budgets';

export type ProjectEndUserPolicy = Schemas['ProjectEndUserPolicy'];
export type ProjectSelfServiceKeysPolicy = Schemas['ProjectSelfServiceKeysPolicy'];
export type ProjectAttributionPolicy = Schemas['ProjectAttributionPolicy'];
export type ProjectLimitTemplates = Schemas['ProjectLimitTemplates'];
export type ProjectAttributionBudgets = Schemas['ProjectAttributionBudgets'];

type ProjectGet = (
  path: Exclude<ProjectPolicyPath, '/api/v1/projects/{project_id}/route-groups'>,
  init: { params: { path: { project_id: string } }; signal?: AbortSignal }
) => Promise<{ data?: unknown; error?: unknown; response: Response }>;

type ProjectPut = (
  path: ProjectPolicyPath,
  init: { params: { path: { project_id: string }; header: ReturnType<typeof ifMatch> }; body: Record<string, unknown> }
) => Promise<{ data?: unknown; error?: unknown; response: Response }>;

export async function getProjectResource<T>(
  path: Exclude<ProjectPolicyPath, '/api/v1/projects/{project_id}/route-groups'>,
  projectId: string,
  signal?: AbortSignal
): Promise<T> {
  return unwrap(
    await (apiClient.GET as ProjectGet)(path, { params: { path: { project_id: projectId } }, signal })
  ) as T;
}

export async function putProjectResource<T>(
  path: ProjectPolicyPath,
  projectId: string,
  etag: string,
  body: Record<string, unknown>
): Promise<T> {
  return unwrap(
    await (apiClient.PUT as ProjectPut)(path, {
      params: { path: { project_id: projectId }, header: ifMatch(etag) },
      body
    })
  ) as T;
}

export type Publication = Schemas['CatalogPublicationResponse'];
export async function getPublication(id: string, signal?: AbortSignal): Promise<Publication> {
  return unwrap(
    await apiClient.GET('/api/v1/projects/{project_id}/catalog', { params: { path: { project_id: id } }, signal })
  );
}
export async function putPublication(id: string, value: Publication): Promise<Publication> {
  return unwrap(
    await apiClient.PUT('/api/v1/projects/{project_id}/catalog', {
      params: { path: { project_id: id }, header: ifMatch(value.etag) },
      body: { enabled: value.enabled, prices_public: value.prices_public }
    })
  );
}

export const deleteProject = async (value: { id: string; etag: string }, requestId: string) =>
  ensureOk(
    await apiClient.DELETE('/api/v1/projects/{project_id}', {
      params: { path: { project_id: value.id }, header: mutationHeaders(value.etag, requestId) }
    })
  );

export async function upsertProjectEndUser(
  projectId: string,
  body: ProjectEndUserUpsertRequest,
  requestId: string
): Promise<ProjectEndUser> {
  return unwrap(
    await apiClient.POST('/api/v1/projects/{project_id}/end-users', {
      params: { path: { project_id: projectId }, header: createHeaders(requestId) },
      body
    })
  );
}

export async function putProjectEndUser(
  projectId: string,
  digest: string,
  etag: string,
  body: ProjectEndUserPutRequest,
  requestId: string
): Promise<ProjectEndUser> {
  return unwrap(
    await apiClient.PUT('/api/v1/projects/{project_id}/end-users/{end_user_digest}', {
      params: { path: { project_id: projectId, end_user_digest: digest }, header: mutationHeaders(etag, requestId) },
      body
    })
  );
}

export async function deleteProjectEndUser(
  projectId: string,
  digest: string,
  etag: string,
  requestId: string
): Promise<void> {
  ensureOk(
    await apiClient.DELETE('/api/v1/projects/{project_id}/end-users/{end_user_digest}', {
      params: { path: { project_id: projectId, end_user_digest: digest }, header: mutationHeaders(etag, requestId) }
    })
  );
}
