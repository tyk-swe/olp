import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { collectAll } from '#lib/management/pagination.js';
import { queryOptions } from '@tanstack/svelte-query';

export type Definition = components['schemas']['GuardrailResponse'];

export const listDefinitions = (signal?: AbortSignal): Promise<Definition[]> =>
  collectAll((query) => apiClient.GET('/api/v1/guardrails', { params: { query }, signal }));

const root = ['guardrails'] as const;

export const guardrailKeys = {
  root,
  credentials: () => [...root, 'credentials'] as const,
  definitions: () => [...root, 'definitions'] as const,
  policies: () => [...root, 'policies'] as const,
  attachments: () => [...root, 'attachments'] as const,
  preview: <Input>(input: Input) => [...root, 'preview', input] as const
};

export const guardrailQueries = {
  definitions: () =>
    queryOptions({ queryKey: guardrailKeys.definitions(), queryFn: ({ signal }) => listDefinitions(signal) })
};
