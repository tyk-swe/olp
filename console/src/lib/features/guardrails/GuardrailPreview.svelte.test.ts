import { expect, it, onTestFinished, vi } from 'vitest';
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

it('renders resolved policy and check names by default and hides raw UUIDs until Show IDs is toggled', async () => {
  const view = await mountPreview({
    partial_visibility: false,
    static_compatible: true,
    entries: [
      {
        policy_id: 'pol-1',
        policy_revision_id: 'pol-rev-4',
        guardrail_id: 'chk-1',
        revision_id: 'chk-rev-3',
        scope: 'route',
        phase: 'input',
        mode: 'enforce',
        notes: []
      },
      {
        policy_id: 'hidden-pol',
        policy_revision_id: 'hidden-pol-rev',
        guardrail_id: 'hidden-chk',
        revision_id: 'hidden-chk-rev',
        scope: 'project',
        phase: 'output',
        mode: 'monitor',
        notes: []
      }
    ]
  });

  await view.inspect('zero-hidden');
  const region = view.result();
  expect(region.textContent).toContain('Production PII & Secrets');
  expect(region.textContent).toContain('Rev 4');
  expect(region.textContent).toContain('PII Redactor');
  expect(region.textContent).toContain('Rev 3');
  expect(region.textContent).toContain('Restricted policy');
  expect(region.textContent).toContain('Restricted check');
  expect(region.textContent).not.toContain('release-id');
  expect(region.textContent).not.toContain('pol-rev-4');
  expect(region.textContent).not.toContain('chk-rev-3');

  const showIdsCheckbox = region.querySelector<HTMLInputElement>('input[type="checkbox"]');
  expect(showIdsCheckbox).not.toBeNull();
  showIdsCheckbox!.click();
  flushSync();

  expect(region.textContent).toContain('release-id');
  expect(region.textContent).toContain('pol-rev-4');
  expect(region.textContent).toContain('chk-rev-3');
});

it('announces preview completion through a persistent status element, ignores Show IDs toggles, and re-announces on refetch', async () => {
  const repeat = Promise.withResolvers<void>();
  onTestFinished(() => repeat.resolve());
  const view = await mountPreview(
    {
      partial_visibility: false,
      static_compatible: true,
      entries: [
        {
          policy_id: 'pol-1',
          policy_revision_id: 'pol-rev-4',
          guardrail_id: 'chk-1',
          revision_id: 'chk-rev-3',
          scope: 'route',
          phase: 'input',
          mode: 'enforce',
          notes: []
        }
      ]
    },
    undefined,
    repeat.promise
  );

  const initialStatus = view.status();
  expect(initialStatus).not.toBeNull();
  expect(initialStatus!.getAttribute('aria-atomic')).toBe('true');
  expect(initialStatus!.textContent).toBe('');

  await view.inspect('zero-hidden');
  const region = view.result();
  expect(region.getAttribute('aria-live')).toBeNull();
  expect(region.getAttribute('role')).toBeNull();
  expect(view.status()).toBe(initialStatus);
  expect(initialStatus!.textContent).toBe('Preview complete. Serving release 41 with 1 guardrail.');

  const showIdsCheckbox = region.querySelector<HTMLInputElement>('input[type="checkbox"]');
  expect(showIdsCheckbox).not.toBeNull();
  showIdsCheckbox!.click();
  flushSync();
  expect(region.textContent).toContain('release-id');
  expect(initialStatus!.textContent).toBe('Preview complete. Serving release 41 with 1 guardrail.');

  view.submit();
  await eventually(() => expect(initialStatus!.textContent).toBe(''));
  repeat.resolve();
  await eventually(() =>
    expect(initialStatus!.textContent).toBe('Preview complete. Serving release 41 with 1 guardrail.')
  );
});

it('keeps the persistent status element empty when the preview request fails', async () => {
  const view = await mountPreview(
    { partial_visibility: false, static_compatible: true, entries: [] },
    undefined,
    Promise.resolve(),
    true
  );
  const status = view.status();
  expect(status).not.toBeNull();
  expect(status!.textContent).toBe('');

  view.selectRoute('zero-hidden');
  view.submit();
  await eventually(() => expect(view.result().querySelector('[role="alert"]')).not.toBeNull());
  expect(status!.textContent).toBe('');
});

async function mountPreview(
  payload: { partial_visibility: boolean; static_compatible?: boolean; entries: PreviewEntry[] },
  selection = { operation: 'generation', surface: 'openai-chat', mode: 'streaming' },
  repeatResponse = Promise.resolve(),
  failPreview = false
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
        case '/api/v1/guardrails':
          return json({
            items: [
              {
                id: 'chk-1',
                name: 'PII Redactor',
                revision: 3,
                revision_id: 'chk-rev-3',
                active_revision_id: 'chk-rev-3'
              }
            ]
          });
        case '/api/v1/guardrail-policies':
          return json({
            items: [
              {
                policy_id: 'pol-1',
                name: 'Production PII & Secrets',
                revision: 4,
                revision_id: 'pol-rev-4',
                active_revision_id: 'pol-rev-4'
              }
            ]
          });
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
          if (failPreview) return json({ title: 'Preview failed', status: 500 }, 500);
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
  const status = () => target.querySelector<HTMLParagraphElement>('p.sr-only[role="status"]');
  await eventually(() => expect(target.querySelector('form')).not.toBeNull());
  function select(index: number, value: string) {
    const field = target.querySelectorAll('select')[index];
    if (!field) throw new Error(`Missing selection ${index}`);
    field.value = value;
    field.dispatchEvent(new Event('input', { bubbles: true }));
    field.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
  }
  function selectRoute(route: string) {
    select(0, route);
    expect(target.querySelector('option[value="other-key"]')).toBeNull();
    select(1, 'key');
    select(2, selection.operation);
    select(3, selection.surface);
    if (selection.mode === 'streaming') select(4, 'streaming');
  }
  function submit() {
    const button = target.querySelector('button');
    expect(button?.disabled).toBe(false);
    button?.click();
    flushSync();
  }
  return {
    result,
    status,
    requested,
    selectRoute,
    submit,
    inspect: async (route: string) => {
      selectRoute(route);
      submit();
      await eventually(() => {
        expect(requested).toHaveBeenLastCalledWith(route);
        expect(result().textContent).toContain('Serving release 41');
      });
    }
  };
}
