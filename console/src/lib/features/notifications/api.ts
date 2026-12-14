import { keepPreviousData, queryOptions } from '@tanstack/svelte-query';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import {
  type CursorPage,
  ensureOk,
  requestOutcome,
  unwrap,
  unwrapOutcome,
  unwrapPage,
  createHeaders,
  ifMatch,
  mutationHeaders
} from '#lib/management/http.js';
import { DEFAULT_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectAll } from '#lib/management/pagination.js';

type Schemas = components['schemas'];

export type Destination = Schemas['NotificationDestination'];
export type CreateDestinationInput = Schemas['CreateNotificationDestinationRequest'];
export type UpdateDestinationInput = Schemas['UpdateNotificationDestinationRequest'];
export type RuleEvent = Schemas['NotificationEvent'];
export type Rule = Schemas['NotificationRule'];
export type CreateRuleInput = Schemas['CreateNotificationRuleRequest'];
export type UpdateRuleInput = Schemas['UpdateNotificationRuleRequest'];
export type Delivery = Schemas['NotificationDelivery'];
export type DestinationTestView =
  Schemas['NotificationDestinationTest'] | { status: 'pending' | 'missing'; failure?: never };

const testPath = '/api/v1/notifications/destinations/{notification_destination_id}/tests/{action_id}';

export async function sendDestinationTest(destinationId: string, actionId: string): Promise<DestinationTestView> {
  const outcome = await requestOutcome(() =>
    apiClient.POST(testPath, {
      params: { path: { notification_destination_id: destinationId, action_id: actionId } },
      signal: AbortSignal.timeout(3000)
    })
  );
  if (
    outcome.kind === 'unavailable' ||
    outcome.kind === 'canceled' ||
    outcome.kind === 'invalid-response' ||
    (outcome.kind === 'failure' && outcome.problem.problem.status >= 500)
  ) {
    return { status: 'pending' };
  }
  return unwrapOutcome(outcome);
}

export async function readDestinationTest(destinationId: string, actionId: string): Promise<DestinationTestView> {
  const response = await apiClient.GET(testPath, {
    params: { path: { notification_destination_id: destinationId, action_id: actionId } },
    signal: AbortSignal.timeout(5000)
  });
  return response.response.status === 404 ? { status: 'missing' } : unwrap(response);
}

export async function createDestination(input: CreateDestinationInput, requestId: string): Promise<Destination> {
  return unwrap(
    await apiClient.POST('/api/v1/notifications/destinations', {
      params: { header: createHeaders(requestId) },
      body: input
    })
  );
}

export async function updateDestination(destination: Destination, input: UpdateDestinationInput): Promise<Destination> {
  return unwrap(
    await apiClient.PATCH('/api/v1/notifications/destinations/{notification_destination_id}', {
      params: { path: { notification_destination_id: destination.id }, header: ifMatch(destination.etag) },
      body: input
    })
  );
}

export async function createRule(input: CreateRuleInput, requestId: string): Promise<Rule> {
  return unwrap(
    await apiClient.POST('/api/v1/notifications/rules', { params: { header: createHeaders(requestId) }, body: input })
  );
}

export async function updateRule(rule: Rule, input: UpdateRuleInput, requestId?: string): Promise<Rule> {
  return unwrap(
    await apiClient.PATCH('/api/v1/notifications/rules/{notification_rule_id}', {
      params: {
        path: { notification_rule_id: rule.id },
        header: requestId ? mutationHeaders(rule.etag, requestId) : ifMatch(rule.etag)
      },
      body: input
    })
  );
}

export const deleteDestination = async (value: { id: string; etag: string }, requestId: string) =>
  ensureOk(
    await apiClient.DELETE('/api/v1/notifications/destinations/{notification_destination_id}', {
      params: { path: { notification_destination_id: value.id }, header: mutationHeaders(value.etag, requestId) }
    })
  );

export const deleteRule = async (value: { id: string; etag: string }, requestId: string) =>
  ensureOk(
    await apiClient.DELETE('/api/v1/notifications/rules/{notification_rule_id}', {
      params: { path: { notification_rule_id: value.id }, header: mutationHeaders(value.etag, requestId) }
    })
  );

const root = ['notifications'] as const;

export const notificationQueries = {
  root,
  destinations: () =>
    queryOptions({
      queryKey: [...root, 'destinations'] as const,
      queryFn: ({ signal }) =>
        collectAll<Destination>((query) =>
          apiClient.GET('/api/v1/notifications/destinations', { params: { query }, signal })
        )
    }),
  rules: () =>
    queryOptions({
      queryKey: [...root, 'rules'] as const,
      queryFn: ({ signal }) =>
        collectAll<Rule>((query) => apiClient.GET('/api/v1/notifications/rules', { params: { query }, signal }))
    }),
  deliveries: (cursor?: string) =>
    queryOptions({
      queryKey: [...root, 'deliveries', cursor] as const,
      queryFn: async ({ signal }): Promise<CursorPage<Delivery>> =>
        unwrapPage(
          await apiClient.GET('/api/v1/notifications/deliveries', {
            params: { query: { limit: DEFAULT_PAGE_SIZE, cursor } },
            signal
          })
        ),
      placeholderData: keepPreviousData
    })
};
