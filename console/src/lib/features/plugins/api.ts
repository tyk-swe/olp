import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import {
  ensureOk,
  errorMessage,
  fieldIssues,
  unwrap,
  ifMatch
} from '#lib/management/http.js';

export type Plugin = components['schemas']['Plugin'];
export type PluginList = components['schemas']['PluginListResponse'];
export type PluginIndex = components['schemas']['PluginIndexResponse'];
export type PluginIndexEntry = components['schemas']['PluginIndexEntry'];
export type PluginIndexRelease = components['schemas']['PluginIndexRelease'];

export async function listPlugins(signal?: AbortSignal): Promise<PluginList> {
  const { data, error, response } = await apiClient.GET('/api/v1/plugins', {
    signal
  });
  return unwrap({ data, error, response });
}

export async function installPlugin(
  module: Blob
): Promise<{ plugin: Plugin; created: boolean }> {
  const { data, error, response } = await apiClient.POST('/api/v1/plugins', {
    // The contract types a binary body as a string; the module is sent as its
    // raw bytes rather than through the client's JSON serializer.
    body: module as unknown as string,
    bodySerializer: (body: unknown) => body,
    headers: { 'Content-Type': 'application/wasm' }
  });
  return {
    plugin: unwrap({ data, error, response }),
    created: response.status === 201
  };
}

export async function approvePlugin(plugin: Plugin): Promise<Plugin> {
  const { data, error, response } = await apiClient.POST(
    '/api/v1/plugins/{plugin_digest}/approve',
    {
      params: {
        path: { plugin_digest: plugin.digest },
        header: ifMatch(plugin.etag)
      },
      body: { origins: plugin.manifest.origins }
    }
  );
  return unwrap({ data, error, response });
}

export async function uninstallPlugin(plugin: Plugin): Promise<void> {
  const { error, response } = await apiClient.DELETE(
    '/api/v1/plugins/{plugin_digest}',
    {
      params: {
        path: { plugin_digest: plugin.digest },
        header: ifMatch(plugin.etag)
      }
    }
  );
  ensureOk({ error, response });
}

export function pluginProblem(error: unknown): string {
  const message = errorMessage(error);
  const field = fieldIssues(error)[0]?.field;
  return field ? `${message} (${field})` : message;
}

export function pluginTitle(plugin: {
  manifest: { name: string; version: string };
}): string {
  return `${plugin.manifest.name} ${plugin.manifest.version}`;
}

export async function getPluginIndex(
  signal?: AbortSignal
): Promise<PluginIndex> {
  const { data, error, response } = await apiClient.GET(
    '/api/v1/plugin-index',
    { signal }
  );
  return unwrap({ data, error, response });
}
