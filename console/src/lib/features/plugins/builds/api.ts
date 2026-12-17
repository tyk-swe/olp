import type { Build, Manifest } from '#lib/domain/plugins/api.js';
import { pluginKeys } from '#lib/domain/plugins/pluginKeys.js';
import { queryOptions } from '@tanstack/svelte-query';
import { createHeaders, mutationHeaders, unwrap } from '#lib/management/http.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';

export async function approveBuild(body: Manifest, requestId: string): Promise<Build> {
  return unwrap(
    await apiClient.POST('/api/v1/code/plugin-builds', { params: { header: createHeaders(requestId) }, body })
  );
}

export async function revokeBuild(id: string, requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/code/plugin-builds/{id}/revoke', {
      params: { path: { id }, header: createHeaders(requestId) }
    })
  );
}

export type Permissions = components['schemas']['CodePluginPermissionsUpdate'];
export type StageInput = components['schemas']['CodePluginStageInput'];
export type StageJob = components['schemas']['CodePluginStageJob'];

export async function startStage(body: StageInput, requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/code/plugin-stage-jobs', { params: { header: createHeaders(requestId) }, body })
  );
}

export const isStaging = (job: StageJob | undefined) => job?.status === 'queued' || job?.status === 'staging';

export const stageQuery = (id: string) =>
  queryOptions({
    queryKey: pluginKeys.stage(id),
    queryFn: async ({ signal }): Promise<StageJob> =>
      unwrap(await apiClient.GET('/api/v1/code/plugin-stage-jobs/{id}', { params: { path: { id } }, signal })),
    enabled: !!id,
    gcTime: 0,
    refetchInterval: ({ state }) => (isStaging(state.data) ? 1000 : false)
  });

export async function approveStage(id: string, body: Permissions, requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/code/plugin-stage-jobs/{id}/approve', {
      params: { path: { id }, header: createHeaders(requestId) },
      body
    })
  );
}

export async function updatePermissions(build: Build, body: Permissions, requestId: string) {
  return unwrap(
    await apiClient.PATCH('/api/v1/code/plugin-builds/{id}/permissions', {
      params: { path: { id: build.id }, header: mutationHeaders(build.etag, requestId) },
      body
    })
  );
}
