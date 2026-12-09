import { apiClient } from '#lib/session/client.js';
import { collectAll } from '#lib/management/pagination.js';
import type { components } from '#lib/management/schema.js';

export type Organization = components['schemas']['Organization'];

export const listOrganizations = (signal?: AbortSignal) =>
  collectAll((query) => apiClient.GET('/api/v1/organizations', { params: { query }, signal }));
