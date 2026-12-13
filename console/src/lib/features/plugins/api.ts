import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { ensureOk, unwrap, ifMatch } from '#lib/management/http.js';

export type Plugin = components['schemas']['Plugin'];
export type PluginList = components['schemas']['PluginListResponse'];
export type PluginIndex = components['schemas']['PluginIndexResponse'];
export type PluginIndexEntry = components['schemas']['PluginIndexEntry'];
export type PluginIndexRelease = components['schemas']['PluginIndexRelease'];

export async function listPlugins(signal?: AbortSignal): Promise<PluginList> {
  return unwrap(await apiClient.GET('/api/v1/plugins', { signal }));
}

export async function installPlugin(module: Blob): Promise<{ plugin: Plugin; created: boolean }> {
  const { data, error, response } = await apiClient.POST('/api/v1/plugins', {
    // The contract types a binary body as a string; the module is sent as its
    // raw bytes rather than through the client's JSON serializer.
    body: module as unknown as string,
    bodySerializer: (body: unknown) => body,
    headers: { 'Content-Type': 'application/wasm' }
  });
  return { plugin: unwrap({ data, error, response }), created: response.status === 201 };
}

export async function approvePlugin(plugin: Plugin): Promise<Plugin> {
  return unwrap(
    await apiClient.POST('/api/v1/plugins/{plugin_digest}/approve', {
      params: { path: { plugin_digest: plugin.digest }, header: ifMatch(plugin.etag) },
      body: { origins: plugin.manifest.origins }
    })
  );
}

export async function uninstallPlugin(plugin: Plugin): Promise<void> {
  const { error, response } = await apiClient.DELETE('/api/v1/plugins/{plugin_digest}', {
    params: { path: { plugin_digest: plugin.digest }, header: ifMatch(plugin.etag) }
  });
  ensureOk({ error, response });
}

export async function getPluginIndex(signal?: AbortSignal): Promise<PluginIndex> {
  return unwrap(await apiClient.GET('/api/v1/plugin-index', { signal }));
}

const root = ['plugins'] as const;

export const pluginKeys = { root, list: () => [...root, 'list'] as const, index: () => [...root, 'index'] as const };
