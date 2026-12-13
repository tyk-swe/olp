import { namedOptions } from '#lib/domain/options.js';
import { queryOptions } from '@tanstack/svelte-query';
import { getProjectRouteGroups, listAllProjectMembers, listProjectMemberships, listProjects } from './api.js';
import { projectKeys } from './api.js';

export const projectQueries = {
  routeGroups: (projectId: string) =>
    queryOptions({
      queryKey: projectKeys.routeGroups(projectId),
      queryFn: ({ signal }) => getProjectRouteGroups(projectId, signal)
    }),
  all: () => queryOptions({ queryKey: projectKeys.all, queryFn: ({ signal }) => listProjects(signal) }),
  memberships: () =>
    queryOptions({
      queryKey: projectKeys.memberships,
      queryFn: ({ signal }) => listProjectMemberships(signal),
      staleTime: 0,
      gcTime: 0
    }),
  allMembers: (projectId: string) =>
    queryOptions({
      queryKey: projectKeys.allMembers(projectId),
      queryFn: ({ signal }) => listAllProjectMembers(projectId, signal)
    })
};

export const projectOptions = () => namedOptions(projectQueries.memberships, 'GET /api/v1/project-memberships');
