import { entityOptions } from '#lib/domain/options.js';
import type { User } from './api.js';
import { queryOptions } from '@tanstack/svelte-query';
import { listUserPage, listUsers } from './api.js';
import { userKeys } from './api.js';

export const userQueries = {
  all: () => queryOptions({ queryKey: userKeys.roster, queryFn: ({ signal }) => listUsers(signal) }),
  page: (cursor?: string) =>
    queryOptions({ queryKey: userKeys.page(cursor), queryFn: ({ signal }) => listUserPage(cursor, signal) })
};

export const personOptions = () =>
  entityOptions(userQueries.all, 'GET /api/v1/users', (user: User) => ({
    value: user.id,
    label: user.display_name || user.email,
    detail: user.active ? user.email : `${user.email}, deactivated`
  }));
