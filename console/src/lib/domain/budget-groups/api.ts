import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrapPage, type CursorPage } from '#lib/management/http.js';
import { PICKER_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectAll } from '#lib/management/pagination.js';
import { named, type EntitySourceParams } from '#lib/components/entityOptions.js';
import { paginatedEntityOptions } from '#lib/domain/entityQuery.js';
import { queryOptions } from '@tanstack/svelte-query';

export type BudgetGroup = components['schemas']['BudgetGroupDetailResponse'];

export const listBudgetGroups = (signal?: AbortSignal): Promise<BudgetGroup[]> =>
  collectAll((query) => apiClient.GET('/api/v1/budget-groups', { params: { query }, signal }));

export async function listBudgetGroupPage(
  cursor?: string,
  signal?: AbortSignal,
  limit = PICKER_PAGE_SIZE
): Promise<CursorPage<BudgetGroup>> {
  return unwrapPage(await apiClient.GET('/api/v1/budget-groups', { params: { query: { limit, cursor } }, signal }));
}

const root = ['budget-groups'] as const;

export const budgetGroupKeys = { root, list: () => [...root, 'list'] as const };

export const budgetGroupQueries = {
  all: () => queryOptions({ queryKey: budgetGroupKeys.list(), queryFn: ({ signal }) => listBudgetGroups(signal) })
};

export const budgetGroupOptions = (params?: EntitySourceParams) =>
  paginatedEntityOptions(
    {
      queryKey: () => [...root, 'picker'] as const,
      queryFn: ({ cursor, signal }) => listBudgetGroupPage(cursor, signal, PICKER_PAGE_SIZE),
      route: 'GET /api/v1/budget-groups',
      format: named
    },
    params
  );
