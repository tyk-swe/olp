import { namedOptions } from '#lib/domain/options.js';
import { queryOptions } from '@tanstack/svelte-query';
import { listBudgetGroups } from './api.js';
import { budgetGroupKeys } from './api.js';

export const budgetGroupQueries = {
  all: () => queryOptions({ queryKey: budgetGroupKeys.list(), queryFn: ({ signal }) => listBudgetGroups(signal) })
};

export const budgetGroupOptions = () => namedOptions(budgetGroupQueries.all, 'GET /api/v1/budget-groups');
