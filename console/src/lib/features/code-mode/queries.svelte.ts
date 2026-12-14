import { createQuery, queryOptions } from '@tanstack/svelte-query';
import { listAllCodeAccounts, listAllCodePools, listAllCodeRoutes, listPoolAccounts } from './api.js';
import { codeKeys } from './api.js';
import type { CodeManagementKind } from './sections.js';

export const codeQueries = {
  allAccounts: (projectId: string) =>
    queryOptions({
      queryKey: codeKeys.allAccounts(projectId),
      queryFn: ({ signal }) => listAllCodeAccounts(projectId, signal)
    }),
  poolAccounts: (projectId: string, poolId: string) =>
    queryOptions({
      queryKey: codeKeys.poolAccounts(projectId, poolId),
      queryFn: ({ signal }) => listPoolAccounts(projectId, poolId, signal),
      enabled: !!projectId && !!poolId
    }),
  allPools: (projectId: string) =>
    queryOptions({
      queryKey: codeKeys.allPools(projectId),
      queryFn: ({ signal }) => listAllCodePools(projectId, signal)
    }),
  allRoutes: (projectId: string) =>
    queryOptions({
      queryKey: codeKeys.allRoutes(projectId),
      queryFn: ({ signal }) => listAllCodeRoutes(projectId, signal)
    })
};

export function useCodeManagementInventory(projectId: () => string, kind: () => CodeManagementKind) {
  const required = $derived({
    accounts: kind() !== 'budgets',
    pools: kind() === 'routes',
    routes: kind() === 'budgets'
  });
  const accounts = createQuery(() => ({ ...codeQueries.allAccounts(projectId()), enabled: required.accounts }));
  const pools = createQuery(() => ({ ...codeQueries.allPools(projectId()), enabled: required.pools }));
  const routes = createQuery(() => ({ ...codeQueries.allRoutes(projectId()), enabled: required.routes }));
  const active = $derived(
    [required.accounts ? accounts : null, required.pools ? pools : null, required.routes ? routes : null].filter(
      (query) => query !== null
    )
  );
  const data = $derived(
    active.some((query) => query.data === undefined)
      ? undefined
      : {
          accounts: required.accounts ? (accounts.data ?? []) : [],
          pools: required.pools ? (pools.data ?? []) : [],
          routes: required.routes ? (routes.data ?? []) : []
        }
  );
  const error = $derived(active.find((query) => query.isError)?.error ?? null);

  return {
    get data() {
      return data;
    },
    get error() {
      return error;
    },
    retry() {
      for (const query of active) void query.refetch();
    }
  };
}
