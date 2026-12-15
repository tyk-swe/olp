import { queryOptions } from '@tanstack/svelte-query';
import { createHeaders, unwrap } from '#lib/management/http.js';
import { collectAll } from '#lib/management/pagination.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { codeKeys } from '../api.js';

type Schemas = components['schemas'];
export type Runner = Schemas['CodePluginRunner'];
export type Pair = Schemas['CodePluginPair'];
export type Command = Schemas['CodePluginCommand'];
export type Result = Schemas['CodePluginResult'];
export type Activation = Schemas['CodePluginActivation'];
export type UsageAction = Schemas['CodePluginUsageAction'];

export function listRunners(projectId: string, signal: AbortSignal) {
  return collectAll<Runner>((query) =>
    apiClient.GET('/api/v1/code/plugin-runners', { params: { query: { ...query, project_id: projectId } }, signal })
  );
}

export async function pairRunner(body: Pair, requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/code/plugin-runners', { params: { header: createHeaders(requestId) }, body })
  );
}

function params(id: string, requestId: string) {
  return { path: { id }, header: createHeaders(requestId) };
}

export async function command(id: string, body: Command, requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/code/plugin-runners/{id}/commands', { params: params(id, requestId), body })
  );
}

export async function activate(id: string, body: Activation, requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/code/plugin-runners/{id}/activate', { params: params(id, requestId), body })
  );
}

export async function revoke(id: string, requestId: string) {
  return unwrap(await apiClient.POST('/api/v1/code/plugin-runners/{id}/revoke', { params: params(id, requestId) }));
}

export async function setPersonalPool(id: string, body: Schemas['CodePluginPersonalPool'], requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/code/plugin-runners/{id}/personal-pools', { params: params(id, requestId), body })
  );
}

export function runnerQuery(projectId: string, ownerId: string) {
  return queryOptions({
    queryKey: [...codeKeys.root, 'runners', projectId, ownerId],
    queryFn: ({ signal }) => listRunners(projectId, signal),
    staleTime: 0
  });
}

export function isOwnedPairedRunner(runner: Runner, projectId: string, ownerId: string | undefined) {
  return (
    runner.project_id === projectId &&
    runner.owner_id === ownerId &&
    runner.placement === 'paired' &&
    !runner.revoked_at
  );
}

export function ownedPairedQuery(projectId: string, ownerId: string, enabled: boolean) {
  return queryOptions({
    ...runnerQuery(projectId, ownerId),
    enabled: enabled && !!ownerId,
    select: (runners) =>
      new Set(runners.filter((runner) => isOwnedPairedRunner(runner, projectId, ownerId)).map((runner) => runner.id))
  });
}

export { updatePermissions } from '../../plugins/builds/api.js';
export type Managed = Schemas['CodePluginManagedRunner'];
export type ConnectToken = Schemas['CodePluginConnectToken'];
export type Lifecycle = Schemas['CodePluginLifecycle']['action'];
export type Upgrade = Schemas['CodePluginUpgrade'];
export type UpgradeResult = Schemas['CodePluginUpgradeResult'];

export async function launchRunner(body: Managed, requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/code/plugin-runners/managed', { params: { header: createHeaders(requestId) }, body })
  );
}

export async function connectToken(body: Schemas['CodePluginConnectRequest'], requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/code/plugin-connect-tokens', { params: { header: createHeaders(requestId) }, body })
  );
}

export async function lifecycle(id: string, action: Lifecycle, requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/code/plugin-runners/{id}/lifecycle', {
      params: params(id, requestId),
      body: { action }
    })
  );
}

export async function upgradeRunner(id: string, body: Upgrade, requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/code/plugin-runners/{id}/upgrade', { params: params(id, requestId), body })
  );
}

export function logsQuery(id: string) {
  return queryOptions({
    queryKey: [...codeKeys.root, 'runner-logs', id],
    gcTime: 0,
    queryFn: async ({ signal }) =>
      unwrap(await apiClient.GET('/api/v1/code/plugin-runners/{id}/logs', { params: { path: { id } }, signal }))
  });
}

export function watchRunner(id: string, refresh: () => Promise<unknown>) {
  if (typeof EventSource === 'undefined') return;
  const stream = new EventSource(`/api/v1/code/plugin-runners/${encodeURIComponent(id)}/events`);
  let timer: ReturnType<typeof setTimeout>;
  function changed() {
    clearTimeout(timer);
    timer = setTimeout(() => void refresh(), 50);
  }
  for (const event of ['state', 'online', 'signed_in', 'blocked_origin']) stream.addEventListener(event, changed);
  return () => {
    clearTimeout(timer);
    stream.close();
  };
}
