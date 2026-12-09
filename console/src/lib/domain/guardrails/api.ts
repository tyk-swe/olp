import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { collectAll } from '#lib/management/pagination.js';

export type Definition = components['schemas']['GuardrailResponse'];

export const listDefinitions = (signal?: AbortSignal): Promise<Definition[]> =>
  collectAll((query) => apiClient.GET('/api/v1/guardrails', { params: { query }, signal }));
