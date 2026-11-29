import { keepPreviousData, queryOptions } from '@tanstack/svelte-query';
import {
  getInvestigation,
  getRun,
  getTask,
  listDelegations,
  listInvestigations,
  listRuns,
  listRunSpans,
  listTasks
} from './api.js';
import { agentKeys } from './agentKeys.js';

const liveQuery = {
  staleTime: 0,
  gcTime: 0,
  retry: false
} as const;

export const agentQueries = {
  delegations: (project: string, cursor?: string, delegationID?: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.delegations(project, cursor, delegationID),
      queryFn: () => listDelegations(project, cursor, delegationID),
      placeholderData: keepPreviousData
    }),
  investigation: (investigationID: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.investigation(investigationID),
      queryFn: () => getInvestigation(investigationID)
    }),
  investigations: (projectID: string, cursor?: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.investigations(projectID, cursor),
      queryFn: () => listInvestigations(projectID, cursor),
      placeholderData: keepPreviousData
    }),
  run: (runID: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.run(runID),
      queryFn: () => getRun(runID)
    }),
  runSpan: (runID: string, spanID: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.runSpans(runID, undefined, spanID),
      queryFn: () => listRunSpans(runID, undefined, spanID)
    }),
  runSpans: (runID: string, cursor?: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.runSpans(runID, cursor),
      queryFn: () => listRunSpans(runID, cursor),
      placeholderData: keepPreviousData
    }),
  runs: (projectID: string, cursor?: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.runs(projectID, cursor),
      queryFn: () => listRuns(projectID, cursor),
      placeholderData: keepPreviousData
    }),
  task: (taskID: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.task(taskID),
      queryFn: () => getTask(taskID)
    }),
  tasks: (projectID: string, cursor?: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.tasks(projectID, cursor),
      queryFn: () => listTasks(projectID, cursor),
      placeholderData: keepPreviousData
    })
};
