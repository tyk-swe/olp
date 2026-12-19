import { listPlugins, getPluginIndex, type Plugin } from '#lib/domain/plugins/api.js';
import { describe, expect, it } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { pluginProblem, pluginTitle } from './pluginIndex';

const plugin: Plugin = {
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
  it('preserves bounded refusal messages and formats plugin titles', async () => {
    serve(() =>
      json(
        {
          status: 422,
          title: 'Invalid manifest',
          detail: 'Manifest is invalid',
          errors: { origins: [{ code: 'invalid', message: 'Use https' }] }
        },
        422
      )
    );
    const error = await listPlugins().catch((cause: unknown) => cause);
    expect(pluginProblem(error)).toBe('Manifest is invalid (origins)');
    expect(pluginProblem(new Error('offline'))).toBe('offline');
    expect(pluginProblem(null)).toBe('The control API could not complete the request.');
    expect(pluginTitle(plugin)).toBe(`${plugin.manifest.name} ${plugin.manifest.version}`);
  });

  it.each([listPlugins, getPluginIndex])('passes cancellation through a read request', async (load) => {
    const controller = new AbortController();
    serve((request) => {
      controller.abort();
      expect(request.signal.aborted).toBe(true);
      return Promise.reject(new DOMException('Cancelled', 'AbortError'));
    });
    await expect(load(controller.signal)).rejects.toMatchObject({ name: 'AbortError' });
  });
});
