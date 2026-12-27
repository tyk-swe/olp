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
  expect(view.requested).toHaveBeenLastCalledWith({
    route_id: 'zero-hidden',
    api_key_id: 'key',
    operation: selection.operation,
    surface: selection.surface,
    mode: selection.mode,
    retains_output: 'false'
  });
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

it('auto-selects single-option fields and loads preview automatically', async () => {
  const requested = vi.fn<(params: Record<string, string>) => void>();
  serve(
    (request) => {
      const url = new URL(request.url);
      switch (url.pathname) {
        case '/api/v1/routes':
          return json({
            items: [
              {
                id: 'only-route',
                slug: 'only-route',
                project_id: 'project-1',
                state: 'active',
                latest_revision: { operations: ['passthrough'], fidelity: { mode: 'transformed' } }
              }
            ]
          });
        case '/api/v1/api-keys':
          return json({ items: [{ id: 'only-key', name: 'Only Key', project_id: 'project-1' }] });
        case '/api/v1/operation-dialects':
          return json({ items: [] });
        case '/api/v1/guardrails':
        case '/api/v1/guardrail-policies':
          return json({ items: [] });
        case '/api/v1/guardrails/preview':
          requested(Object.fromEntries(url.searchParams));
          return json({
            release_id: 'rel-1',
            release_sequence: 12,
            stale: false,
            partial_visibility: false,
            static_compatible: true,
            entries: []
          });
        default:
          return json({ title: 'unexpected' }, 404);
      }
    },
    ['read']
  );

  const { target } = mountWithState(GuardrailPreview, undefined, { attach: true });
  await eventually(() => {
    expect(requested).toHaveBeenCalledExactlyOnceWith({
      route_id: 'only-route',
      api_key_id: 'only-key',
      operation: 'passthrough',
      surface: 'native',
      mode: 'unary',
      retains_output: 'false'
    });
    expect(target.querySelector('[aria-label="Preview result"]')?.textContent).toContain('Serving release 12');
  });
});

it.each([
  { label: 'route', props: { initialRouteId: 'route-p2-b' }, expectedRoute: 'route-p2-b', expectedKey: 'key-p2-a' },
  { label: 'api-key', props: { initialKeyId: 'key-p2-b' }, expectedRoute: 'route-p2-a', expectedKey: 'key-p2-b' },
  { label: 'project', props: { initialProjectId: 'project-2' }, expectedRoute: 'route-p2-a', expectedKey: 'key-p2-a' }
])(
  'pre-fills first valid options for multi-option fields from $label attachment context and allows manual override',
  async ({ props, expectedRoute, expectedKey }) => {
    const requested = vi.fn<(params: Record<string, string>) => void>();
    serve(
      (request) => {
        const url = new URL(request.url);
        switch (url.pathname) {
          case '/api/v1/routes':
            return json({
              items: [
                {
                  id: 'route-p1',
                  slug: 'route-p1',
                  project_id: 'project-1',
                  state: 'active',
                  latest_revision: { operations: ['generation', 'batch'], fidelity: { mode: 'transformed' } }
                },
                {
                  id: 'route-p2-a',
                  slug: 'route-p2-a',
                  project_id: 'project-2',
                  state: 'active',
                  latest_revision: { operations: ['generation', 'batch'], fidelity: { mode: 'transformed' } }
                },
                {
                  id: 'route-p2-b',
                  slug: 'route-p2-b',
                  project_id: 'project-2',
                  state: 'active',
                  latest_revision: { operations: ['generation', 'batch'], fidelity: { mode: 'transformed' } }
                }
              ]
            });
          case '/api/v1/api-keys':
            return json({
              items: [
                { id: 'key-p1', name: 'Key P1', project_id: 'project-1' },
                { id: 'key-p2-a', name: 'Key P2 A', project_id: 'project-2' },
                { id: 'key-p2-b', name: 'Key P2 B', project_id: 'project-2' }
              ]
            });
          case '/api/v1/operation-dialects':
          case '/api/v1/guardrails':
          case '/api/v1/guardrail-policies':
            return json({ items: [] });
          case '/api/v1/guardrails/preview':
            requested(Object.fromEntries(url.searchParams));
            return json({
              release_id: 'rel-ctx',
              release_sequence: 7,
              stale: false,
              partial_visibility: false,
              static_compatible: true,
              entries: []
            });
          default:
            return json({ title: 'unexpected' }, 404);
        }
      },
      ['read']
    );

    const { target } = mountWithState(GuardrailPreview, props, { attach: true });
    await eventually(() => {
      expect(requested).toHaveBeenCalledExactlyOnceWith({
        route_id: expectedRoute,
        api_key_id: expectedKey,
        operation: 'generation',
        surface: 'openai-chat',
        mode: 'unary',
        retains_output: 'false'
      });
    });

    const selects = target.querySelectorAll<HTMLSelectElement>('select');
    selects[3].value = 'anthropic-messages';
    selects[3].dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    await eventually(() => {
      expect(requested).toHaveBeenLastCalledWith({
        route_id: expectedRoute,
        api_key_id: expectedKey,
        operation: 'generation',
        surface: 'anthropic-messages',
        mode: 'unary',
        retains_output: 'false'
      });
    });
  }
);

it('preserves valid API key and operation when switching routes and clears invalid dependent selections', async () => {
  const requested = vi.fn<(params: Record<string, string>) => void>();
  serve(
    (request) => {
      const url = new URL(request.url);
      switch (url.pathname) {
        case '/api/v1/routes':
          return json({
            items: [
              {
                id: 'route-a',
                slug: 'route-a',
                project_id: 'project-1',
                state: 'active',
                latest_revision: { operations: ['generation', 'batch'], fidelity: { mode: 'transformed' } }
              },
              {
                id: 'route-b',
                slug: 'route-b',
                project_id: 'project-1',
                state: 'active',
                latest_revision: { operations: ['generation', 'speech'], fidelity: { mode: 'transformed' } }
              },
              {
                id: 'route-c',
                slug: 'route-c',
                project_id: 'project-2',
                state: 'active',
                latest_revision: { operations: ['batch'], fidelity: { mode: 'transformed' } }
              }
            ]
          });
        case '/api/v1/api-keys':
          return json({
            items: [
              { id: 'key-1a', name: 'Key 1A', project_id: 'project-1' },
              { id: 'key-1b', name: 'Key 1B', project_id: 'project-1' },
              { id: 'key-2a', name: 'Key 2A', project_id: 'project-2' }
            ]
          });
        case '/api/v1/operation-dialects':
        case '/api/v1/guardrails':
        case '/api/v1/guardrail-policies':
          return json({ items: [] });
        case '/api/v1/guardrails/preview':
          requested(Object.fromEntries(url.searchParams));
          return json({
            release_id: 'rel-1',
            release_sequence: 5,
            stale: false,
            partial_visibility: false,
            static_compatible: true,
            entries: []
          });
        default:
          return json({ title: 'unexpected' }, 404);
      }
    },
    ['read']
  );

  const { target } = mountWithState(GuardrailPreview, undefined, { attach: true });
  await eventually(() => expect(target.querySelector('form')).not.toBeNull());

  const select = (index: number, value: string) => {
    const field = target.querySelectorAll<HTMLSelectElement>('select')[index];
    field.value = value;
    field.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
  };

  select(0, 'route-a');
  select(1, 'key-1b');
  select(2, 'generation');
  select(3, 'anthropic-messages');

  await eventually(() => {
    expect(requested).toHaveBeenCalledExactlyOnceWith({
      route_id: 'route-a',
      api_key_id: 'key-1b',
      operation: 'generation',
      surface: 'anthropic-messages',
      mode: 'unary',
      retains_output: 'false'
    });
  });

  // Switch to route-b in the same project that also supports generation -> key, operation, surface preserved
  select(0, 'route-b');
  await eventually(() => {
    expect(requested).toHaveBeenLastCalledWith({
      route_id: 'route-b',
      api_key_id: 'key-1b',
      operation: 'generation',
      surface: 'anthropic-messages',
      mode: 'unary',
      retains_output: 'false'
    });
  });

  // Switch to route-c in project-2 (1 key, 1 operation 'batch', multiple batch surfaces) -> key & operation auto-select, surface clears
  select(0, 'route-c');
  const selects = target.querySelectorAll<HTMLSelectElement>('select');
  expect(selects[1].value).toBe('key-2a');
  expect(selects[2].value).toBe('batch');
  expect(selects[3].value).toBe('');
  // Must not fire preview until surface is valid
  expect(requested).toHaveBeenCalledTimes(2);
});

it('retains previous preview result while updating, aborts superseded requests, and supports manual refresh', async () => {
  const secondResponse = Promise.withResolvers<Response>();
  const thirdResponse = Promise.withResolvers<Response>();
  const signals: AbortSignal[] = [];
  const requested = vi.fn<(params: Record<string, string>) => void>();
  onTestFinished(() => {
    secondResponse.resolve(
      json({ release_id: 'r', release_sequence: 1, stale: false, partial_visibility: false, entries: [] })
    );
    thirdResponse.resolve(
      json({ release_id: 'r', release_sequence: 1, stale: false, partial_visibility: false, entries: [] })
    );
  });

  serve(
    (request) => {
      const url = new URL(request.url);
      switch (url.pathname) {
        case '/api/v1/routes':
          return json({
            items: [
              {
                id: 'route-1',
                slug: 'route-1',
                project_id: 'project-1',
                state: 'active',
                latest_revision: { operations: ['generation'], fidelity: { mode: 'transformed' } }
              }
            ]
          });
        case '/api/v1/api-keys':
          return json({ items: [{ id: 'key-1', name: 'Key 1', project_id: 'project-1' }] });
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
        case '/api/v1/guardrails/preview': {
          signals.push(request.signal);
          requested(Object.fromEntries(url.searchParams));
          const call = requested.mock.calls.length;
          if (call === 1) {
            return json({
              release_id: 'rel-41',
              release_sequence: 41,
              stale: false,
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
            });
          }
          if (call === 2) return secondResponse.promise;
          if (call === 3) return thirdResponse.promise;
          return json({
            release_id: 'rel-43',
            release_sequence: 43,
            stale: false,
            partial_visibility: false,
            static_compatible: true,
            entries: []
          });
        }
        default:
          return json({ title: 'unexpected' }, 404);
      }
    },
    ['read']
  );

  const { target } = mountWithState(GuardrailPreview, { initialRouteId: 'route-1' }, { attach: true });
  await eventually(() => {
    const region = target.querySelector('[aria-label="Preview result"]');
    expect(region?.textContent).toContain('Serving release 41');
    expect(region?.textContent).toContain('Production PII & Secrets');
  });

  // Switch surface to openai-responses -> second request starts while previous result stays mounted with Updating...
  const selects = target.querySelectorAll<HTMLSelectElement>('select');
  selects[3].value = 'openai-responses';
  selects[3].dispatchEvent(new Event('change', { bubbles: true }));
  flushSync();

  await eventually(() => {
    expect(requested).toHaveBeenCalledTimes(2);
    const region = target.querySelector('[aria-label="Preview result"]');
    expect(region?.textContent).toContain('Serving release 41');
    expect(region?.textContent).toContain('Production PII & Secrets');
    expect(region?.textContent).toContain('Updating…');
  });

  // Toggle Provider retains output before second request resolves -> aborts request #2 and starts #3
  const retainsCheckbox = target.querySelector<HTMLInputElement>('form input[type="checkbox"]');
  expect(retainsCheckbox).not.toBeNull();
  retainsCheckbox!.click();
  flushSync();

  await eventually(() => {
    expect(requested).toHaveBeenCalledTimes(3);
    expect(signals[1].aborted).toBe(true);
    expect(target.querySelector('[aria-label="Preview result"]')?.textContent).toContain('Production PII & Secrets');
  });

  thirdResponse.resolve(
    json({
      release_id: 'rel-42',
      release_sequence: 42,
      stale: false,
      partial_visibility: false,
      static_compatible: true,
      entries: []
    })
  );

  await eventually(() => {
    const region = target.querySelector('[aria-label="Preview result"]');
    expect(region?.textContent).toContain('Serving release 42');
    expect(region?.textContent).toContain('No guardrails apply to this selection');
  });

  // Secondary manual refresh button triggers a fresh request
  const refreshButton = target.querySelector<HTMLButtonElement>('form button[type="submit"]');
  expect(refreshButton?.textContent?.trim()).toBe('Refresh preview');
  expect(refreshButton?.classList.contains('button-secondary')).toBe(true);
  refreshButton!.click();
  flushSync();

  await eventually(() => {
    expect(requested).toHaveBeenCalledTimes(4);
    expect(target.querySelector('[aria-label="Preview result"]')?.textContent).toContain('Serving release 43');
  });
});

it('displays human-readable surface labels for uninspected operations', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      switch (url.pathname) {
        case '/api/v1/routes':
          return json({
            items: [
              {
                id: 'route-uninspected',
                slug: 'route-uninspected',
                project_id: 'project-1',
                state: 'active',
                latest_revision: {
                  operations: ['bedrock_invoke', 'realtime', 'passthrough'],
                  fidelity: { mode: 'transformed' }
                }
              }
            ]
          });
        case '/api/v1/api-keys':
          return json({ items: [{ id: 'key-1', name: 'Key 1', project_id: 'project-1' }] });
        case '/api/v1/operation-dialects':
        case '/api/v1/guardrails':
        case '/api/v1/guardrail-policies':
          return json({ items: [] });
        case '/api/v1/guardrails/preview':
          return json({
            release_id: 'rel-1',
            release_sequence: 1,
            stale: false,
            partial_visibility: false,
            static_compatible: true,
            entries: []
          });
        default:
          return json({ title: 'unexpected' }, 404);
      }
    },
    ['read']
  );

  const { target } = mountWithState(GuardrailPreview, undefined, { attach: true });
  await eventually(() => expect(target.querySelector('form')).not.toBeNull());

  const selects = target.querySelectorAll<HTMLSelectElement>('select');
  const surfaceLabels = () =>
    [...selects[3].querySelectorAll('option')]
      .filter((option) => option.value !== '')
      .map((option) => ({ value: option.value, label: option.textContent?.trim() }));

  selects[2].value = 'bedrock_invoke';
  selects[2].dispatchEvent(new Event('change', { bubbles: true }));
  flushSync();
  expect(surfaceLabels()).toEqual([{ value: 'bedrock-invoke', label: 'Bedrock Invoke' }]);

  selects[2].value = 'realtime';
  selects[2].dispatchEvent(new Event('change', { bubbles: true }));
  flushSync();
  expect(surfaceLabels()).toEqual([
    { value: 'openai-realtime', label: 'OpenAI Realtime' },
    { value: 'gemini-live', label: 'Gemini Live' },
    { value: 'native-duplex', label: 'Native Duplex' }
  ]);

  selects[2].value = 'passthrough';
  selects[2].dispatchEvent(new Event('change', { bubbles: true }));
  flushSync();
  expect(surfaceLabels()).toEqual([{ value: 'native', label: 'Native Passthrough' }]);
});

async function mountPreview(
  payload: { partial_visibility: boolean; static_compatible?: boolean; entries: PreviewEntry[] },
  selection = { operation: 'generation', surface: 'openai-chat', mode: 'streaming' }
) {
  const fixtures = ['zero-hidden', 'one-hidden', 'several-hidden'];
  const requested = vi.fn<(params: Record<string, string>) => void>();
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
          requested(Object.fromEntries(url.searchParams));
          return json({ release_id: 'release-id', release_sequence: 41, stale: true, ...payload });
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
  return {
    result,
    requested,
    inspect: async (route: string) => {
      select(0, route);
      expect(target.querySelector('option[value="other-key"]')).toBeNull();
      select(3, selection.surface);
      if (selection.mode === 'streaming') select(4, 'streaming');
      await eventually(() => {
        expect(requested).toHaveBeenLastCalledWith(
          expect.objectContaining({
            route_id: route,
            api_key_id: 'key',
            operation: selection.operation,
            surface: selection.surface,
            mode: selection.mode
          })
        );
        expect(result().textContent).toContain('Serving release 41');
      });
    }
  };
}
