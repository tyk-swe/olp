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
export type AlertFinding = Schemas['AlertFinding'];
export type AlertFindingStatus = Schemas['AlertFindingStatus'];
export type AlertFindingCount = Schemas['AlertFindingCountResponse'];
export type UpdateAlertFindingInput = Schemas['UpdateAlertFindingRequest'];
export type AlertFilter = { status?: AlertFindingStatus; event?: RuleEvent; project_id?: string };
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

export async function updateAlertFinding(finding: AlertFinding, status: AlertFindingStatus): Promise<AlertFinding> {
  return unwrap(
    await apiClient.PATCH('/api/v1/notifications/alerts/{alert_finding_id}', {
      params: { path: { alert_finding_id: finding.id }, header: ifMatch(finding.etag) },
      body: { status }
    })
  );
}

const root = ['notifications'] as const;
const alertsRoot = [...root, 'alerts'] as const;

export const notificationQueries = {
  root,
  alertsRoot,
  alerts: (filter: AlertFilter = {}, cursor?: string, limit = DEFAULT_PAGE_SIZE) =>
    queryOptions({
      queryKey: [
        ...alertsRoot,
        'list',
        filter.status ?? '',
        filter.event ?? '',
        filter.project_id ?? '',
        cursor ?? '',
        limit
      ] as const,
      queryFn: async ({ signal }): Promise<CursorPage<AlertFinding>> =>
        unwrapPage(
          await apiClient.GET('/api/v1/notifications/alerts', {
            params: {
              query: {
                limit,
                cursor,
                ...(filter.status ? { status: filter.status } : {}),
                ...(filter.event ? { event: filter.event } : {}),
                ...(filter.project_id ? { project_id: filter.project_id } : {})
              }
            },
            signal
          })
        ),
      placeholderData: keepPreviousData
    }),
  openAlertCount: () =>
    queryOptions({
      queryKey: [...alertsRoot, 'count'] as const,
      queryFn: async ({ signal }): Promise<AlertFindingCount> =>
        unwrap(await apiClient.GET('/api/v1/notifications/alerts/count', { signal })),
      staleTime: 30_000,
      refetchInterval: 60_000
    }),
  openAlertPreview: () =>
    queryOptions({
      queryKey: [...alertsRoot, 'preview'] as const,
      queryFn: async ({ signal }): Promise<CursorPage<AlertFinding>> =>
        unwrapPage(
          await apiClient.GET('/api/v1/notifications/alerts', {
            params: { query: { status: 'open', limit: 5 } },
            signal
          })
        ),
      staleTime: 15_000
    }),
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
