import { queryOptions } from '@tanstack/svelte-query';
import { getPublicCatalog, listCatalog, listOperationDialects, listRoutes } from './api.js';
import { catalogKeys } from './api.js';
import { routeKeys } from './api.js';

export const routeQueries = {
  catalog: (projectId?: string) =>
    queryOptions({
      queryKey: catalogKeys.publicCatalog(projectId),
      queryFn: ({ signal }) => (projectId ? getPublicCatalog(projectId, signal) : listCatalog(signal))
    }),
  all: () => queryOptions({ queryKey: routeKeys.all(), queryFn: ({ signal }) => listRoutes(signal) }),
  dialects: () =>
    queryOptions({
      queryKey: routeKeys.dialects(),
      staleTime: Infinity,
      gcTime: Infinity,
      queryFn: ({ signal }) => listOperationDialects(signal)
    })
};
