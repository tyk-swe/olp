import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { collectAll } from '#lib/management/pagination.js';
import { namedOptions } from '#lib/domain/entityQuery.js';
import { queryOptions } from '@tanstack/svelte-query';

export type BudgetGroup = components['schemas']['BudgetGroupDetailResponse'];

export const listBudgetGroups = (signal?: AbortSignal): Promise<BudgetGroup[]> =>
  collectAll((query) => apiClient.GET('/api/v1/budget-groups', { params: { query }, signal }));

const root = ['budget-groups'] as const;

export const budgetGroupKeys = { root, list: () => [...root, 'list'] as const };

export const budgetGroupQueries = {
  all: () => queryOptions({ queryKey: budgetGroupKeys.list(), queryFn: ({ signal }) => listBudgetGroups(signal) })
};

export const budgetGroupOptions = () => namedOptions(budgetGroupQueries.all, 'GET /api/v1/budget-groups');
