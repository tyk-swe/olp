import { createHeaders, unwrap } from '#lib/management/http.js';
import { collectAll } from '#lib/management/pagination.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';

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

export async function command(id: string, body: Command) {
  return unwrap(
    await apiClient.POST('/api/v1/code/plugin-runners/{id}/commands', { params: params(id, crypto.randomUUID()), body })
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
