import { flushSync } from 'svelte';
import { expect, it } from 'vitest';
import { json, problem, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import type { ProviderResource } from './api.js';
import RetainedResourceControls from './RetainedResourceControls.svelte';

function makeResource(id: string, updatedAt = '2026-12-25T23:00:00Z'): ProviderResource {
  return {
    id,
    kind: 'batch',
    api_key_id: '22222222-2222-2222-2222-222222222222',
    api_key_name: 'prod-batch-key',
    route: 'gpt-4o-batch',
    provider_id: '33333333-3333-3333-3333-333333333333',
    provider_name: 'OpenAI Prod',
    upstream_id: `upstream_${id}`,
    upstream_model: 'gpt-4o-mini',
    state: 'completed',
    expires_at: null,
    created_at: '2026-12-25T22:00:00Z',
    updated_at: updatedAt,
    settlement: {
      state: 'uncertain',
      expected_results: 10,
      settled_results: 8,
      uncertain_results: 2,
      last_error_class: null,
      close_after: '2026-12-26T00:00:00Z',
      closed_at: null
    },
    retained_settlement: {
      state: 'evidence_missing',
      missing_evidence: true,
      remote_terminated: false,
      terminal_at: null,
      last_error: null,
      next_observation_at: '2026-12-26T00:00:00Z',
      models: ['gpt-4o-mini']
    }
  };
}

it('resets hint, evidence, and action errors on resource.id change while preserving drafts on same-resource updates', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      if (request.method === 'POST' && url.pathname === '/api/v1/provider-resources/res-a/reconcile') {
        return problem(502, 'Reconciliation failed for res-a');
      }
      return json({ title: 'not found' }, 404);
    },
    ['read', 'configure', 'settings']
  );

  const props = $state({ resource: makeResource('res-a'), changed: () => {} });
  const { target } = mountWithState(RetainedResourceControls, props, { attach: true });

  const hintInput = findControl(target, 'Upstream resource hint (optional)', HTMLInputElement);
  const evidenceInput = findControl(target, 'Verified usage evidence', HTMLTextAreaElement);
  setFieldValue(hintInput, 'hint-a');
  setFieldValue(evidenceInput, '{"evidence":"a"}');

  clickButton(target, 'Reconcile');
  await eventually(() => expect(target.textContent).toContain('Reconciliation failed for res-a'));

  // Updating the same resource (e.g. polling refetch) must not wipe active drafts or state.
  props.resource = makeResource('res-a', '2026-12-25T23:05:00Z');
  flushSync();
  expect(hintInput.value).toBe('hint-a');
  expect(evidenceInput.value).toBe('{"evidence":"a"}');
  expect(target.textContent).toContain('Reconciliation failed for res-a');

  // Switching to a different resource.id resets hint, evidence, and action errors.
  props.resource = makeResource('res-b');
  flushSync();
  expect(hintInput.value).toBe('');
  expect(evidenceInput.value).toBe('');
  expect(target.textContent).not.toContain('Reconciliation failed for res-a');
});
