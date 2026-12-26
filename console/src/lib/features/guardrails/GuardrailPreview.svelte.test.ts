import { expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState } from '#test/mount.js';
import GuardrailPreview from './GuardrailPreview.svelte';
import type { PreviewEntry } from './api';

it.each([
  { operation: 'generation', surface: 'gemini-interactions', mode: 'streaming' },
  { operation: 'speech', surface: 'openai', mode: 'streaming' },
  { operation: 'batch', surface: 'openai-batch', mode: 'unary' }
])('requests the preview for $operation on $surface', async (selection) => {
  const view = await mountPreview({ partial_visibility: false, static_compatible: true, entries: [] }, selection);
  await view.inspect('zero-hidden');
});

async function mountPreview(
  payload: { partial_visibility: boolean; static_compatible?: boolean; entries: PreviewEntry[] },
  selection = { operation: 'generation', surface: 'openai-chat', mode: 'streaming' },
  repeatResponse = Promise.resolve()
) {
  const fixtures = ['zero-hidden', 'one-hidden', 'several-hidden'];
  const requested = vi.fn<(route: string) => void>();
  serve(
    (request) => {
      const url = new URL(request.url);
      switch (url.pathname) {
        case '/api/v1/routes':
          return json({
            items: fixtures.map((id) => ({
              id,
              slug: id,
              project_id: 'project',
              state: 'active',
              latest_revision: { operations: [selection.operation], fidelity: { mode: 'transformed' } }
            }))
          });
        case '/api/v1/api-keys':
          return json({
            items: [
              { id: 'key', name: 'Key', project_id: 'project' },
              { id: 'other-key', name: 'Other Key', project_id: 'other-project' }
            ]
          });
        case '/api/v1/operation-dialects':
          return json({ items: [] });
        case '/api/v1/guardrails/preview':
          expect(request.method).toBe('GET');
          expect(request.body).toBeNull();
          expect(Object.fromEntries(url.searchParams)).toEqual({
            route_id: expect.stringMatching(/hidden$/),
            api_key_id: 'key',
            operation: selection.operation,
            surface: selection.surface,
            mode: selection.mode,
            retains_output: 'false'
          });
          requested(url.searchParams.get('route_id') ?? '');
          return (requested.mock.calls.length > 1 ? repeatResponse : Promise.resolve()).then(() =>
            json({ release_id: 'release-id', release_sequence: 41, stale: true, ...payload })
          );
        default:
          return json({ title: 'unexpected request' }, 404);
      }
    },
    ['read']
  );
  const { target } = mountWithState(GuardrailPreview, undefined, { attach: true });
  const result = () => {
    const region = target.querySelector('[aria-label="Preview result"]');
    if (!region) throw new Error('Missing preview result');
    return region;
  };
  await eventually(() => expect(target.querySelector('form')).not.toBeNull());
  function select(index: number, value: string) {
    const field = target.querySelectorAll('select')[index];
    if (!field) throw new Error(`Missing selection ${index}`);
    field.value = value;
    field.dispatchEvent(new Event('input', { bubbles: true }));
    field.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
  }
  function submit() {
    const button = target.querySelector('button');
    expect(button?.disabled).toBe(false);
    button?.click();
    flushSync();
  }
  return {
    result,
    requested,
    submit,
    inspect: async (route: string) => {
      select(0, route);
      expect(target.querySelector('option[value="other-key"]')).toBeNull();
      select(1, 'key');
      select(2, selection.operation);
      select(3, selection.surface);
      if (selection.mode === 'streaming') select(4, 'streaming');
      submit();
      await eventually(() => {
        expect(requested).toHaveBeenLastCalledWith(route);
        expect(result().textContent).toContain('Serving release 41');
      });
    }
  };
}
