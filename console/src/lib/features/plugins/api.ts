import type { Plugin } from '#lib/domain/plugins/api.js';
import { apiClient } from '#lib/session/client.js';
import { ensureOk, unwrap, ifMatch } from '#lib/management/http.js';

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
