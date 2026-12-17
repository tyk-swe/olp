import type { Build, Registry } from './api.js';
import { queryOptions } from '@tanstack/svelte-query';
import { getPluginIndex, listPlugins, listBuilds, getPluginRegistry, getPluginRuntime } from './api.js';
import { pluginKeys } from './pluginKeys.js';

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
