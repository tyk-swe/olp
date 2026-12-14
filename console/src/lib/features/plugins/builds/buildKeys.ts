import { queryOptions } from '@tanstack/svelte-query';
import { listBuilds, listCommunityPackages } from './api';

export const buildQuery = queryOptions({
  queryKey: ['code-plugin-builds'],
  queryFn: ({ signal }) => listBuilds(signal),
  staleTime: 0
});

export const registryQuery = queryOptions({
  queryKey: ['code-plugin-registry'],
  queryFn: ({ signal }) => listCommunityPackages(signal),
  networkMode: 'always',
  retry: false
});
