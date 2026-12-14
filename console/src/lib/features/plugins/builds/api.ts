import { queryOptions } from '@tanstack/svelte-query';
import { createHeaders, unwrap } from '#lib/management/http.js';
import { collectAll } from '#lib/management/pagination.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { pluginKeys } from '../api.js';

export type Build = components['schemas']['CodePluginBuild'];
export type Manifest = components['schemas']['CodePluginManifest'];

export async function listCommunityPackages(signal: AbortSignal) {
  return unwrap(await apiClient.GET('/api/v1/code/plugin-registry', { signal })).packages;
}

export function listBuilds(signal: AbortSignal): Promise<Build[]> {
  return collectAll<Build>((query) => apiClient.GET('/api/v1/code/plugin-builds', { params: { query }, signal }));
}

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

export const buildQuery = queryOptions({
  queryKey: [...pluginKeys.root, 'builds'],
  queryFn: ({ signal }) => listBuilds(signal),
  staleTime: 0
});

export const registryQuery = queryOptions({
  queryKey: [...pluginKeys.root, 'registry'],
  queryFn: ({ signal }) => listCommunityPackages(signal),
  networkMode: 'always',
  retry: false
});
