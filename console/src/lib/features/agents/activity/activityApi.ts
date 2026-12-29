import { apiClient } from '#lib/session/client.js';
import type { components } from '#lib/management/schema.js';
import { unwrap, unwrapPage, createHeaders } from '#lib/management/http.js';
import { DEFAULT_PAGE_SIZE } from '#lib/management/pageSizes.js';

export type ToolCall = components['schemas']['MCPToolCallResponse'];
export type ToolCallStatus = ToolCall['status'];
export type ToolCallAnalytics = components['schemas']['MCPToolCallAnalyticsResponse'];
export type ToolCallAnalyticsPoint = components['schemas']['MCPToolCallAnalyticsPoint'];
export type ToolCallBreakdown = components['schemas']['MCPToolCallBreakdownResponse'];
export type ToolCallBreakdownItem = components['schemas']['MCPToolCallBreakdownItem'];
export type ToolCallBreakdownDimension = ToolCallBreakdown['dimension'];

export interface ToolCallListFilters {
  project?: string;
  key?: string;
  server?: string;
  toolAlias?: string;
  status?: ToolCallStatus | '';
  isError?: boolean;
  startedAfter?: string;
  startedBefore?: string;
}

export interface ToolCallAnalyticsQuery {
  start: string;
  end: string;
  granularity?: 'hour' | 'day';
  project?: string;
  key?: string;
  server?: string;
  toolAlias?: string;
  status?: ToolCallStatus | '';
  isError?: boolean;
}

export interface ToolCallBreakdownQuery extends Omit<ToolCallAnalyticsQuery, 'granularity'> {
  dimension: ToolCallBreakdownDimension;
  limit?: number;
}

export const listRuns = async (project?: string, cursor?: string, signal?: AbortSignal) =>
  unwrapPage(
    await apiClient.GET('/api/v1/agent-runs', {
      params: { query: { project_id: project || undefined, cursor, limit: DEFAULT_PAGE_SIZE } },
      signal
    })
  );

export const getRun = async (runID: string, signal?: AbortSignal) =>
  unwrap(await apiClient.GET('/api/v1/agent-runs/{run_id}', { params: { path: { run_id: runID } }, signal }));

export const listTasks = async (project?: string, cursor?: string, signal?: AbortSignal) =>
  unwrapPage(
    await apiClient.GET('/api/v1/a2a-tasks', {
      params: { query: { project_id: project || undefined, cursor, limit: DEFAULT_PAGE_SIZE } },
      signal
    })
  );

export const getTask = async (taskID: string, signal?: AbortSignal) =>
  unwrap(await apiClient.GET('/api/v1/a2a-tasks/{task_id}', { params: { path: { task_id: taskID } }, signal }));

export const listDelegations = async (project?: string, cursor?: string, delegationID?: string, signal?: AbortSignal) =>
  unwrapPage(
    await apiClient.GET('/api/v1/agent-delegations', {
      params: {
        query: {
          project_id: project || undefined,
          delegation_id: delegationID || undefined,
          cursor,
          limit: DEFAULT_PAGE_SIZE
        }
      },
      signal
    })
  );

export const listRunSpans = async (runID: string, cursor?: string, spanID?: string, signal?: AbortSignal) =>
  unwrapPage(
    await apiClient.GET('/api/v1/agent-runs/{run_id}/spans', {
      params: { path: { run_id: runID }, query: { cursor, limit: DEFAULT_PAGE_SIZE, span_id: spanID } },
      signal
    })
  );

export const listExposures = async (key?: string, cursor?: string, signal?: AbortSignal) =>
  unwrapPage(
    await apiClient.GET('/api/v1/execution-debits', {
      params: { query: { api_key_id: key || undefined, cursor, limit: DEFAULT_PAGE_SIZE } },
      signal
    })
  );

export const listToolCalls = async (filters: ToolCallListFilters = {}, cursor?: string, signal?: AbortSignal) =>
  unwrapPage(
    await apiClient.GET('/api/v1/mcp-tool-calls', {
      params: {
        query: {
          project_id: filters.project || undefined,
          api_key_id: filters.key || undefined,
          server_id: filters.server || undefined,
          tool_alias: filters.toolAlias || undefined,
          status: filters.status || undefined,
          is_error: filters.isError ? true : undefined,
          started_after: filters.startedAfter || undefined,
          started_before: filters.startedBefore || undefined,
          cursor,
          limit: DEFAULT_PAGE_SIZE
        }
      },
      signal
    })
  );

export const getToolCallAnalytics = async (query: ToolCallAnalyticsQuery, signal?: AbortSignal) =>
  unwrap(
    await apiClient.GET('/api/v1/mcp-tool-calls/analytics', {
      params: {
        query: {
          start: query.start,
          end: query.end,
          granularity: query.granularity,
          project_id: query.project || undefined,
          api_key_id: query.key || undefined,
          server_id: query.server || undefined,
          tool_alias: query.toolAlias || undefined,
          status: query.status || undefined,
          is_error: query.isError ? true : undefined
        }
      },
      signal
    })
  );

export const getToolCallAnalyticsBreakdown = async (query: ToolCallBreakdownQuery, signal?: AbortSignal) =>
  unwrap(
    await apiClient.GET('/api/v1/mcp-tool-calls/analytics/breakdown', {
      params: {
        query: {
          start: query.start,
          end: query.end,
          dimension: query.dimension,
          limit: query.limit,
          project_id: query.project || undefined,
          api_key_id: query.key || undefined,
          server_id: query.server || undefined,
          tool_alias: query.toolAlias || undefined,
          status: query.status || undefined,
          is_error: query.isError ? true : undefined
        }
      },
      signal
    })
  );

export const getToolCall = async (id: string, signal?: AbortSignal) =>
  unwrap(await apiClient.GET('/api/v1/mcp-tool-calls/{call_id}', { params: { path: { call_id: id } }, signal }));
export const resolveToolCall = async (
  id: string,
  body: components['schemas']['MCPToolCallResolveRequest'],
  requestId: string
) =>
  unwrap(
    await apiClient.POST('/api/v1/mcp-tool-calls/{call_id}/resolve', {
      body,
      params: { path: { call_id: id }, header: createHeaders(requestId) }
    })
  );
export const getRemoteTask = async (id: string) =>
  unwrap(await apiClient.GET('/api/v1/a2a-tasks/{task_id}/remote', { params: { path: { task_id: id } } }));
export const cancelRemoteTask = async (id: string) =>
  unwrap(await apiClient.POST('/api/v1/a2a-tasks/{task_id}/cancel', { params: { path: { task_id: id } } }));
