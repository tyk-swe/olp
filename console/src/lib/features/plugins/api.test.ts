import { describe, expect, it } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import * as api from './api';
import { pluginProblem, pluginTitle } from './pluginIndex';

const plugin: api.Plugin = {
  digest: 'abcdef0123456789abcdef',
  etag: 'build-tag',
  abi_version: 2,
  approved_at: null,
  approved_by: null,
  approved_by_email: null,
  installed_at: '2026-10-22T00:00:00Z',
  installed_by: 'owner',
  installed_by_email: 'owner@example.test',
  size_bytes: 3,
  manifest: {
    name: 'Fixture plugin',
    version: '1',
    origins: ['https://tools.example.test'],
    capabilities: { guardrail: true },
    profiles: []
  }
};

describe('plugin HTTP contracts', () => {
  it('reads installed plugins and the reviewed index', async () => {
    const controller = new AbortController();
    serve((request) => {
      route(request, 'GET', new URL(request.url).pathname);
      switch (new URL(request.url).pathname) {
        case '/api/v1/plugins':
          return json({ items: [plugin] });
        case '/api/v1/plugin-index':
          return json({ entries: [{ name: 'reviewed' }] });
        default:
          return json({ status: 404, title: 'Wrong collection' }, 404);
      }
    });
    expect(await api.listPlugins(controller.signal)).toEqual({
      items: [plugin]
    });
    expect(await api.getPluginIndex(controller.signal)).toEqual({
      entries: [{ name: 'reviewed' }]
    });
  });

  it.each([200, 201])(
    'uploads unchanged binary bytes and reports creation from HTTP %i',
    async (status) => {
      const bytes = new Uint8Array([0, 255, 7]);
      serve(async (request) => {
        route(request, 'POST', '/api/v1/plugins');
        expect(request.headers.get('Content-Type')).toBe('application/wasm');
        expect(new Uint8Array(await request.arrayBuffer())).toEqual(bytes);
        return json(plugin, status);
      });
      expect(await api.installPlugin(new Blob([bytes]))).toEqual({
        plugin,
        created: status === 201
      });
    }
  );

  it('approves exactly the declared origins and deletes the selected build conditionally', async () => {
    serve(async (request) => {
      expect(request.headers.get('If-Match')).toBe(`"${plugin.etag}"`);
      if (request.method === 'POST') {
        route(request, 'POST', `/api/v1/plugins/${plugin.digest}/approve`);
        expect(await request.json()).toEqual({
          origins: plugin.manifest.origins
        });
        return json({ ...plugin, approved_by: 'owner' });
      }
      route(request, 'DELETE', `/api/v1/plugins/${plugin.digest}`);
      return new Response(null, { status: 204 });
    });
    expect((await api.approvePlugin(plugin)).approved_by).toBe('owner');
    await expect(api.uninstallPlugin(plugin)).resolves.toBeUndefined();
    serve(() => json({ status: 412, title: 'Build changed' }, 412));
    await expect(api.uninstallPlugin(plugin)).rejects.toMatchObject({
      problem: { status: 412 }
    });
  });

  it('preserves bounded refusal messages and formats plugin titles', async () => {
    serve(() =>
      json(
        {
          status: 422,
          title: 'Invalid manifest',
          detail: 'Manifest is invalid',
          errors: {
            origins: [{ code: 'invalid', message: 'Use https' }]
          }
        },
        422
      )
    );
    const error = await api.listPlugins().catch((cause: unknown) => cause);
    expect(pluginProblem(error)).toBe('Manifest is invalid (origins)');
    expect(pluginProblem(new Error('offline'))).toBe('offline');
    expect(pluginProblem(null)).toBe(
      'The control API could not complete the request.'
    );
    expect(pluginTitle(plugin)).toBe(
      `${plugin.manifest.name} ${plugin.manifest.version}`
    );
  });

  it.each([api.listPlugins, api.getPluginIndex])(
    'passes cancellation through a read request',
    async (load) => {
      const controller = new AbortController();
      serve((request) => {
        controller.abort();
        expect(request.signal.aborted).toBe(true);
        return Promise.reject(new DOMException('Cancelled', 'AbortError'));
      });
      await expect(load(controller.signal)).rejects.toMatchObject({
        name: 'AbortError'
      });
    }
  );
});
