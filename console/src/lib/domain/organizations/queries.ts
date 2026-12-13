import { namedOptions } from '#lib/domain/options.js';
import { queryOptions } from '@tanstack/svelte-query';
import { listOrganizations } from './api.js';
import { organizationKeys } from './api.js';

export const organizationQueries = {
  all: () => queryOptions({ queryKey: organizationKeys.all, queryFn: ({ signal }) => listOrganizations(signal) })
};

export const organizationOptions = () => namedOptions(organizationQueries.all, 'GET /api/v1/organizations');
