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
import { listServers } from '#lib/features/agents/servers/serverApi.js';
import { agentKeys } from './agentKeys.js';

const liveQuery = { staleTime: 0, gcTime: 0, retry: false } as const;

export const agentQueries = {
  servers: () => queryOptions({ queryKey: agentKeys.servers(), queryFn: ({ signal }) => listServers(signal) }),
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
