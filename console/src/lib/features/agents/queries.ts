import { publicationKeys } from '#lib/domain/publications/api.js';
import { keepPreviousData, queryOptions } from '@tanstack/svelte-query';
import {
  getRun,
  getTask,
  listDelegations,
  listRuns,
  listRunSpans,
  listTasks
} from '#lib/features/agents/activity/activityApi.js';
import { getInvestigation, listInvestigations } from '#lib/features/agents/investigations/investigationApi.js';
import { listServerCatalog, listServers } from '#lib/features/agents/servers/serverApi.js';

const liveQuery = { staleTime: 0, gcTime: 0, retry: false } as const;

export const agentQueries = {
  servers: () => queryOptions({ queryKey: agentKeys.servers(), queryFn: ({ signal }) => listServers(signal) }),
  serverCatalog: () =>
    queryOptions({
      queryKey: agentKeys.serverCatalog(),
      queryFn: ({ signal }) => listServerCatalog(signal),
      staleTime: Infinity
    }),
  delegations: (project: string, cursor?: string, delegationID?: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.delegations(project, cursor, delegationID),
      queryFn: ({ signal }) => listDelegations(project, cursor, delegationID, signal),
      placeholderData: keepPreviousData
    }),
  investigation: (investigationID: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.investigation(investigationID),
      queryFn: ({ signal }) => getInvestigation(investigationID, signal)
    }),
  investigations: (projectID: string, cursor?: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.investigations(projectID, cursor),
      queryFn: ({ signal }) => listInvestigations(projectID, cursor, signal),
      placeholderData: keepPreviousData
    }),
  run: (runID: string) =>
    queryOptions({ ...liveQuery, queryKey: agentKeys.run(runID), queryFn: ({ signal }) => getRun(runID, signal) }),
  runSpan: (runID: string, spanID: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.runSpans(runID, undefined, spanID),
      queryFn: ({ signal }) => listRunSpans(runID, undefined, spanID, signal)
    }),
  runSpans: (runID: string, cursor?: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.runSpans(runID, cursor),
      queryFn: ({ signal }) => listRunSpans(runID, cursor, undefined, signal),
      placeholderData: keepPreviousData
    }),
  runs: (projectID: string, cursor?: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.runs(projectID, cursor),
      queryFn: ({ signal }) => listRuns(projectID, cursor, signal),
      placeholderData: keepPreviousData
    }),
  task: (taskID: string) =>
    queryOptions({ ...liveQuery, queryKey: agentKeys.task(taskID), queryFn: ({ signal }) => getTask(taskID, signal) }),
  tasks: (projectID: string, cursor?: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.tasks(projectID, cursor),
      queryFn: ({ signal }) => listTasks(projectID, cursor, signal),
      placeholderData: keepPreviousData
    })
};

const servers = [...publicationKeys.root, 'servers'] as const;

export const agentKeys = {
  server: (id: string) => [...servers, id] as const,
  call: (id: string) => ['mcp-tool-call', id] as const,
  grants: () => ['mcp-grants'] as const,
  mcpExecutables: () => ['mcp-executables'] as const,
  serverCatalog: () => ['mcp-server-catalog'] as const,
  servers: () => servers,
  delegationOptions: (keyID: string) => ['agent-delegation-options', keyID] as const,
  runs: (project: string, cursor?: string) => ['agent-runs', project, cursor ?? ''] as const,
  run: (runID: string) => ['agent-run', runID] as const,
  runSpans: (runID: string, cursor?: string, spanID?: string) =>
    ['agent-run-spans', runID, cursor ?? '', spanID ?? ''] as const,
  investigations: (project: string, cursor?: string) => ['investigations', project, cursor ?? ''] as const,
  investigation: (id: string) => ['investigation', id] as const,
  tasks: (project: string, cursor?: string) => ['a2a-tasks', project, cursor ?? ''] as const,
  task: (taskID: string) => ['a2a-task', taskID] as const,
  delegations: (project: string, cursor?: string, delegationID?: string) =>
    ['agent-delegations', project, cursor ?? '', delegationID ?? ''] as const,
  allToolCalls: ['mcp-tool-calls'] as const,
  toolCalls: (filters: Record<string, string | boolean | undefined>, cursor?: string) =>
    ['mcp-tool-calls', filters, cursor ?? ''] as const,
  toolCallAnalytics: (filters: Record<string, string | boolean | undefined>) =>
    ['mcp-tool-calls', 'analytics', filters] as const,
  toolCallBreakdown: (dimension: string, filters: Record<string, string | boolean | undefined>) =>
    ['mcp-tool-calls', 'analytics-breakdown', dimension, filters] as const,
  allExposures: ['execution-debits'] as const,
  exposures: (key: string, cursor?: string) => ['execution-debits', key, cursor ?? ''] as const
};
