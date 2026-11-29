import { queryOptions } from '@tanstack/svelte-query';
import { listUserPage, listUsers } from './api.js';
import { userKeys } from './userKeys.js';

export const userQueries = {
  all: () =>
    queryOptions({
      queryKey: userKeys.roster,
      queryFn: ({ signal }) => listUsers(signal)
    }),
  page: (cursor?: string) =>
    queryOptions({
      queryKey: userKeys.page(cursor),
      queryFn: ({ signal }) => listUserPage(cursor, signal)
    })
};
