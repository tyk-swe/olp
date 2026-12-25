import { expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, mountWithState, setFieldValue } from '#test/mount.js';
import { ConfigurationDraft } from './configurationDraft.svelte';
import ProviderHealthPolicyEditor from './ProviderHealthPolicyEditor.svelte';

it('displays inherited installation defaults, edits overrides, and resets to defaults', async () => {
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/settings') {
        return json({
          items: [
            {
              key: 'health.failure_threshold',
              value: '8',
              etag: 'e1',
              updated_at: '2026-01-01T00:00:00Z',
              updated_by: 'owner'
            },
            {
              key: 'health.circuit_open_seconds',
              value: '45',
              etag: 'e2',
              updated_at: '2026-01-01T00:00:00Z',
              updated_by: 'owner'
            }
          ]
        });
      }
      return json({});
    },
    ['read', 'settings']
  );

  const draft = new ConfigurationDraft({
    kind: 'openai',
    auth_mode: 'api_key',
    profile_id: 'openai-generation',
    profile_revision: '1',
    endpoint: null,
    api_version: null,
    cloud_region: null,
    cloud_project: null,
    deployment: null,
    options: { vendor_id: 'openai', limits: null, credential_headers: [], models: {}, shared_token_quotas: [] }
  });
  const onChange = vi.fn();

  const { target } = mountWithState(ProviderHealthPolicyEditor, { draft, idPrefix: 'test', onChange });

  const thresholdInput = () => {
    const el = target.querySelector<HTMLInputElement>('#test-health-failure_threshold');
    if (!el) throw new Error('Missing failure_threshold input');
    return el;
  };
  const openInput = () => {
    const el = target.querySelector<HTMLInputElement>('#test-health-circuit_open_seconds');
    if (!el) throw new Error('Missing circuit_open_seconds input');
    return el;
  };

  await eventually(() => expect(thresholdInput().placeholder).toBe('8 (default)'));
  expect(openInput().placeholder).toBe('45 (default)');
  expect(target.textContent).toContain('Inherits installation default (8 failures)');

  // Set partial override.
  setFieldValue(thresholdInput(), '2');
  expect(onChange).toHaveBeenCalledTimes(1);
  expect(draft.at(['options', 'health_policy', 'failure_threshold'])).toBe(2);
  await eventually(() => expect(target.textContent).toContain('Overrides installation default (8 failures)'));

  // Out-of-range value displays inline field error.
  setFieldValue(openInput(), '5000');
  await eventually(() =>
    expect(target.querySelector('#test-health-circuit_open_seconds-error')?.textContent).toContain('1 to 3600 seconds')
  );

  // Reset clears options.health_policy completely.
  clickButton(target, 'Reset to installation defaults');
  expect(draft.at(['options', 'health_policy'])).toBeUndefined();
  expect(draft.configuration().options?.health_policy).toBeUndefined();
});
