import { unwrap } from '#lib/management/http.js';
import { collectAll } from '#lib/management/pagination.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { queryOptions } from '@tanstack/svelte-query';

export type Runtime = components['schemas']['CodePluginRuntime'];
export type Registry = components['schemas']['CodePluginRegistry'];
export type RegistryItem = Registry['items'][number];
export type Build = components['schemas']['CodePluginBuild'];
export type Manifest = components['schemas']['CodePluginManifest'];

export type Plugin = components['schemas']['Plugin'];
export type PluginList = components['schemas']['PluginListResponse'];
export type PluginIndex = components['schemas']['PluginIndexResponse'];
export type PluginIndexEntry = components['schemas']['PluginIndexEntry'];
export type PluginIndexRelease = components['schemas']['PluginIndexRelease'];

export async function listPlugins(signal?: AbortSignal): Promise<PluginList> {
  return unwrap(await apiClient.GET('/api/v1/plugins', { signal }));
}

export async function getPluginIndex(signal?: AbortSignal): Promise<PluginIndex> {
  return unwrap(await apiClient.GET('/api/v1/plugin-index', { signal }));
}

export function listBuilds(signal?: AbortSignal): Promise<Build[]> {
  return collectAll<Build>((query) => apiClient.GET('/api/v1/code/plugin-builds', { params: { query }, signal }));
}

export async function getPluginRuntime(signal?: AbortSignal): Promise<Runtime> {
  return unwrap(await apiClient.GET('/api/v1/code/plugin-runtime', { signal }));
}
export async function getPluginRegistry(signal?: AbortSignal): Promise<Registry> {
  return unwrap(await apiClient.GET('/api/v1/code/plugin-registry', { signal }));
}

const root = ['plugins'] as const;
export const pluginKeys = {
  root,
  stage: (id: string) => [...root, 'stage', id] as const,
  list: [...root, 'list'] as const,
  index: [...root, 'index'] as const,
  builds: [...root, 'builds'] as const,
  runtime: [...root, 'runtime'] as const,
  registry: [...root, 'registry'] as const
};

export const pluginQueries = {
  list: () => queryOptions({ queryKey: pluginKeys.list, queryFn: ({ signal }) => listPlugins(signal) }),
  index: () => queryOptions({ queryKey: pluginKeys.index, queryFn: ({ signal }) => getPluginIndex(signal) }),
  builds: () =>
    queryOptions({ queryKey: pluginKeys.builds, queryFn: ({ signal }) => listBuilds(signal), staleTime: 0 }),
  runtime: () =>
    queryOptions({ queryKey: pluginKeys.runtime, queryFn: ({ signal }) => getPluginRuntime(signal), staleTime: 0 }),
  registry: () =>
    queryOptions({
      queryKey: pluginKeys.registry,
      queryFn: ({ signal }) => getPluginRegistry(signal),
      networkMode: 'always',
      retry: false
    })
};

export const activeBuilds = (builds: Build[]) => builds.filter((build) => !build.revoked_at);

export const registryByPackage = (registry: Registry) => new Map(registry.items.map((item) => [item.package, item]));
