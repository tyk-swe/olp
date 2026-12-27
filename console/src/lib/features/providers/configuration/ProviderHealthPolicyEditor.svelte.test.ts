import { expect, it, vi } from 'vitest';
import { HEALTH_SETTINGS } from '#lib/features/settings/validation.js';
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

  const { target } = mountWithState(
    ProviderHealthPolicyEditor,
    { draft, idPrefix: 'test', onChange },
    { attach: true }
  );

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
  expect(target.querySelector('.suffix')).toBeNull();
  for (const spec of HEALTH_SETTINGS) {
    const input = target.querySelector<HTMLInputElement>(`#test-health-${spec.field}`);
    expect(input).not.toBeNull();
    const control = input?.closest('.form-field-control.has-unit');
    expect(control?.querySelector('.form-field-unit')?.textContent).toBe(spec.unit);
    const hint = target.querySelector(`#test-health-${spec.field}-hint`);
    expect(hint?.textContent).toContain(spec.providerHelp);
    expect(target.querySelector(`#test-health-${spec.field}-unit`)?.textContent).toBe(spec.unit);
    expect(input?.getAttribute('aria-describedby')?.split(' ')).toEqual([
      `test-health-${spec.field}-hint`,
      `test-health-${spec.field}-unit`
    ]);
  }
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

  // Reset clears options.health_policy completely and hands focus to the first threshold input.
  const resetButton = Array.from(target.querySelectorAll<HTMLButtonElement>('button')).find(
    (btn) => btn.textContent?.trim() === 'Reset to installation defaults'
  );
  if (!resetButton) throw new Error('Missing Reset to installation defaults button');
  resetButton.focus();
  clickButton(target, 'Reset to installation defaults');
  expect(draft.at(['options', 'health_policy'])).toBeUndefined();
  expect(draft.configuration().options?.health_policy).toBeUndefined();
  await eventually(() => expect(document.activeElement).toBe(thresholdInput()));
});
