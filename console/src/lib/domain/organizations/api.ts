import { projectKeys } from '#lib/domain/projects/api.js';
import { apiClient } from '#lib/session/client.js';
import { collectAll } from '#lib/management/pagination.js';
import type { components } from '#lib/management/schema.js';
import { namedOptions } from '#lib/domain/entityQuery.js';
import { queryOptions } from '@tanstack/svelte-query';

export type Organization = components['schemas']['Organization'];

export const listOrganizations = (signal?: AbortSignal) =>
  collectAll((query) => apiClient.GET('/api/v1/organizations', { params: { query }, signal }));

const root = [...projectKeys.root, 'organizations'] as const;

export const organizationKeys = {
  root,
  all: [...root, 'all'] as const,
  members: (organizationId: string) => [...root, organizationId, 'members'] as const,
  projects: (organizationId: string) => [...root, organizationId, 'projects'] as const,
  projectMembers: (organizationId: string, projectId: string) =>
    [...root, organizationId, projectId, 'members'] as const
};

export const organizationQueries = {
  all: () => queryOptions({ queryKey: organizationKeys.all, queryFn: ({ signal }) => listOrganizations(signal) })
};

export const organizationOptions = () => namedOptions(organizationQueries.all, 'GET /api/v1/organizations');
