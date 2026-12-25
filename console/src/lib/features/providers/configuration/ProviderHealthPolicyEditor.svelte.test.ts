import { expect, it, vi } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState, setFieldValue } from '#test/mount.js';
import { provider as providerFixture } from '#lib/features/providers/test/fixtures.js';
import { providerEditValues, validateProviderSettings } from '#lib/features/providers/providerEditor.js';
import ProviderHealthPolicyEditor from './ProviderHealthPolicyEditor.svelte';

it('shows inherited installation defaults, saves partial overrides, and resets to defaults', async () => {
  serve(
    routes({
      'GET /api/v1/settings': {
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
      }
    }),
    ['read', 'configure']
  );

  const values = providerEditValues(providerFixture());
  const onChange = vi.fn();
  const { target } = mountWithState(ProviderHealthPolicyEditor, { values, onChange });

  const threshold = () => target.querySelector<HTMLInputElement>('#detail-health-failure_threshold');
  const openSeconds = () => target.querySelector<HTMLInputElement>('#detail-health-circuit_open_seconds');

  await eventually(() => expect(threshold()?.placeholder).toBe('Default: 8 failures'));
  expect(openSeconds()?.placeholder).toBe('Default: 45 seconds');
  expect(target.textContent).toContain('Inherits installation default: 8 failures');
  expect(findButton(target, 'Reset to defaults')).toBeUndefined();

  setFieldValue(threshold()!, '2');
  setFieldValue(openSeconds()!, '120');
  expect(onChange).toHaveBeenCalledTimes(2);
  expect(values.document.at(['options', 'health_policy'])).toEqual({ failure_threshold: 2, circuit_open_seconds: 120 });
  expect(validateProviderSettings(values).ok).toBe(true);

  await eventually(() => expect(findButton(target, 'Reset to defaults')).toBeDefined());
  clickButton(target, 'Reset to defaults');
  expect(values.document.at(['options', 'health_policy'])).toBeUndefined();
  await eventually(() => expect(findButton(target, 'Reset to defaults')).toBeUndefined());

  // Out-of-range value is rejected by validateProviderSettings with a field-level error.
  setFieldValue(threshold()!, '0');
  const invalid = validateProviderSettings(values);
  expect(invalid.ok).toBe(false);
  if (!invalid.ok) {
    expect(invalid.fieldErrors?.healthFailureThreshold).toBe('Use an integer from 1 to 1000.');
  }
});

it('displays and validates pre-existing server health_policy overrides', async () => {
  serve(routes({ 'GET /api/v1/settings': { items: [] } }), ['read', 'configure']);
  const existing = providerFixture();
  const values = providerEditValues({
    ...existing,
    configuration: {
      ...existing.configuration,
      options: {
        vendor_id: null,
        limits: null,
        credential_headers: [],
        models: {},
        shared_token_quotas: [],
        health_policy: { failure_threshold: 2, circuit_open_seconds: 120 }
      }
    }
  });
  const { target } = mountWithState(ProviderHealthPolicyEditor, { values });
  const threshold = () => target.querySelector<HTMLInputElement>('#detail-health-failure_threshold');
  const openSeconds = () => target.querySelector<HTMLInputElement>('#detail-health-circuit_open_seconds');

  await eventually(() => expect(threshold()?.value).toBe('2'));
  expect(openSeconds()?.value).toBe('120');
  expect(target.textContent).toContain('Overridden (default: 5 failures)');
  expect(validateProviderSettings(values).ok).toBe(true);
});
