import { queryOptions } from '@tanstack/svelte-query';
import {
  getPublicCatalog,
  listCatalog,
  listOperationDialects,
  listRoutes
} from './api.js';
import { catalogKeys } from './catalogKeys.js';
import { routeKeys } from './routeKeys.js';

export const routeQueries = {
  catalog: (projectId?: string) =>
    queryOptions({
      queryKey: catalogKeys.publicCatalog(projectId),
      queryFn: ({ signal }) =>
        projectId ? getPublicCatalog(projectId, signal) : listCatalog(signal)
    }),
  all: () =>
    queryOptions({
      queryKey: routeKeys.all(),
      queryFn: ({ signal }) => listRoutes(signal)
    }),
  dialects: () =>
    queryOptions({
      queryKey: routeKeys.dialects(),
      queryFn: ({ signal }) => listOperationDialects(signal)
    })
};
