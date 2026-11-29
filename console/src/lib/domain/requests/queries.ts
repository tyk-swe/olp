import { queryOptions } from '@tanstack/svelte-query';
import { listRequests, type RequestFilters } from './api.js';
import { requestKeys } from './requestKeys.js';

export const requestQueries = {
  overview: () =>
    queryOptions({
      queryKey: requestKeys.overview(),
      queryFn: ({ signal }) => listRequests({ limit: 5 }, signal)
    }),
  page: (applied: Omit<RequestFilters, 'cursor'>, cursor?: string) =>
    queryOptions({
      queryKey: requestKeys.page(applied, cursor),
      queryFn: ({ signal }) => listRequests({ ...applied, cursor }, signal)
    })
};
