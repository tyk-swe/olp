import RouteRevisionHistory from '#lib/features/routes/revisions/RouteRevisionHistory.svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { flushSync, tick } from 'svelte';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, mountState, mountWithState } from '#test/mount.js';
import type { RouteActivation, RouteDraft } from '#lib/features/routes/api.js';
import { routeKeys } from '#lib/domain/routes/api.js';
import { toasts } from '#lib/components/toasts.svelte.js';
import { emptyBehavior } from './routeBehavior.js';
import RouteDraftEditor from './RouteDraftEditor.svelte';
import RouteResilienceEditor from './RouteResilienceEditor.svelte';
import RouteTargets from './RouteTargets.svelte';
import { RouteDraftEditorState } from './routeDraftEditor.svelte.js';

vi.mock('$app/navigation', () => ({ beforeNavigate: vi.fn(), goto: vi.fn() }));
afterEach(() => toasts.clear());
const lastToast = () => toasts.items.at(-1)?.message;

const draft: RouteDraft = {
  id: 'draft-id',
  etag: 'version-1',
  slug: 'example',
  state: 'draft',
  project_id: null,
  project_name: null,
  operations: ['generation'],
  overall_timeout_ms: 30000,
  max_attempts: 2,
  fidelity: { mode: 'strict' },
  targets: [
    {
      id: 'target-id',
      provider_id: 'provider-id',
      provider_model_id: 'model-id',
      provider_name: 'Provider',
      provider_model: 'model',
      available: true,
      lifecycle: null,
      position: 0,
      priority: 1,
      weight: 100,
      timeout_ms: 10000,
      tags: [],
      shadow: null
    }
  ],
  fallbacks: [],
  selectors: [],
  retry: {},
  affinity: null,
  budget: null,
  passthrough: null,
  certification: 'uncertified',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z'
};

const activation: RouteActivation = {
  draft_etag: 'version-2',
  revision: 3,
  revision_id: 'revision-id',
  route_id: 'route-id',
  runtime_generation: { id: 'generation-id', sequence: 4 }
};

function serveEditor() {
  const load = vi.fn(() => json(draft));
  const activate = vi.fn<(request: Request) => Response>(() => json(activation));
  serve(
    routes({
      [`GET /api/v1/routes/${draft.id}`]: () => problem(404, 'Missing route'),
      [`GET /api/v1/route-drafts/${draft.id}`]: load,
      [`POST /api/v1/route-drafts/${draft.id}/activate`]: activate,
      'GET /api/v1/provider-models': () => problem(503, 'Model inventory unavailable')
    }),
    ['read', 'configure']
  );
  return { load, activate };
}

it('publishes a pass-through route that was switched back to modeled operations', async () => {
  const { load, activate } = serveEditor();
  load.mockImplementation(() =>
    json({
      ...draft,
      operations: ['passthrough'],
      max_attempts: 1,
      passthrough: { dialect: 'bound-native', methods: ['GET'], paths: ['/v1/*'], acknowledge_opaque_unmetered: true }
    })
  );
  const { target } = mountWithState(RouteDraftEditor, { routeId: draft.id, draft: true }, { attach: true });
  const checkbox = (text: string) =>
    [...target.querySelectorAll('label')]
      .find((label) => label.textContent?.includes(text))
      ?.querySelector<HTMLInputElement>('input[type="checkbox"]');

  const panel = await eventually(() => {
    const summary = [...target.querySelectorAll('summary')].find((item) =>
      item.textContent?.includes('Protocol, fidelity & tool execution')
    );
    expect(summary).toBeDefined();
    return summary!;
  });
  panel.click();
  flushSync();
  await eventually(() => expect(checkbox('Serve unmodeled provider endpoints')?.checked).toBe(true));

  checkbox('Serve unmodeled provider endpoints')!.click();
  flushSync();
  checkbox('Text generation')!.click();
  flushSync();
  findButton(target, 'Save & publish')!.click();

  await eventually(() => expect(activate).toHaveBeenCalledOnce());
});

it.each(['existing', 'missing'] as const)('links history to a draft only when it is %s', async (association) => {
  const draftId = association === 'existing' ? draft.id : null;
  const detail = vi.fn(() => json({ draft_id: draftId }));
  serve(
    routes({
      [`GET /api/v1/routes/${activation.route_id}`]: () => detail(),
      [`GET /api/v1/routes/${activation.route_id}/revisions`]: { items: [] }
    }),
    ['read']
  );
  const { target, client } = mountWithState(RouteRevisionHistory, { routeId: activation.route_id });
  await eventually(() =>
    expect(client.getQueryData(routeKeys.detail(activation.route_id))).toMatchObject({ draft_id: draftId })
  );
  flushSync();
  const draftLink = [...target.querySelectorAll('nav a')].find((link) => link.textContent?.trim() === 'Draft');
  if (draftId) expect(draftLink?.getAttribute('href')).toMatch(/\/routes\/draft-id\?draft=1$/);
  else expect(draftLink).toBeUndefined();
});

it('compares retry settings when only route behavior changed', async () => {
  const path = `/api/v1/routes/${activation.route_id}`;
  const behavior = (max_retries: number) => ({
    ...emptyBehavior(),
    retry: { timeout: { max_retries, base_backoff_ms: 200, max_backoff_ms: 2000, respect_retry_after: true } }
  });
  const revision = { ...draft, activated_at: draft.created_at, max_attempts: 3 };
  serve(
    routes({
      [`GET ${path}`]: { draft_id: draft.id },
      [`GET ${path}/revisions`]: {
        items: [
          { ...revision, ...behavior(2), id: 'new', revision: 3 },
          { ...revision, ...behavior(1), id: 'old', revision: 2 }
        ]
      },
      [`GET ${path}/revisions/diff`]: {
        from_revision: 2,
        to_revision: 3,
        operations_added: [],
        operations_removed: [],
        targets_added: [],
        targets_removed: [],
        targets_changed: [],
        behavior_changed: true,
        behavior_before: behavior(1),
        behavior_after: behavior(2)
      }
    }),
    ['read']
  );
  const { target } = mountWithState(RouteRevisionHistory, { routeId: activation.route_id });
  await eventually(() => expect(findButton(target, 'Compare')).toBeDefined());
  findButton(target, 'Compare')?.click();
  await eventually(() => expect(target.textContent).toContain('Route settings'));
  const diff = target.querySelector('[aria-label="Revision differences"]')?.textContent;
  expect(diff).toMatch(/Route settings\s*Behavior/);
  expect(diff).toMatch(/Before \(revision 2\).*"max_retries":\s*1\b.*After \(revision 3\).*"max_retries":\s*2\b/s);
});

async function editor(): Promise<RouteDraftEditorState> {
  const { value: state } = mountState(() => new RouteDraftEditorState(draft.id, true));
  await eventually(() => expect(state.slug).toBe(draft.slug));
  return state;
}

describe('route draft editor', () => {
  it('hydrates a draft and maintains operation choices', async () => {
    serveEditor();
    const state = await editor();
    expect(state.targets).toMatchObject([{ providerModelId: 'model-id' }]);
    expect(state.sync.dirty).toBe(false);

    state.toggleOperation('embeddings', true);
    state.toggleOperation('embeddings', true);
    flushSync();

    expect(state.operations).toEqual(['generation', 'embeddings']);
    expect(state.sync.dirty).toBe(true);
    state.toggleOperation('embeddings', false);
    expect(state.operations).toEqual(['generation']);
  });

  it('activates a saved draft and reports its published revision', async () => {
    const { activate } = serveEditor();
    const state = await editor();
    await state.save();
    flushSync();
    expect(activate).toHaveBeenCalledOnce();
    expect(activate.mock.calls[0][0].body).toBeNull();
    expect(lastToast()).toContain('revision 3');
    expect(toasts.items.at(-1)?.action).toEqual({ label: 'Test in Playground', href: '/playground?route=example' });
  });

  it('clones an active route with a -copy slug suffix and hydrated settings', async () => {
    const source = {
      id: 'source-route',
      etag: 'etag-source',
      slug: 'gpt-4o-prod',
      state: 'active',
      project_id: 'proj-1',
      project_name: 'Customer Support',
      revision_count: 2,
      created_at: '2026-01-01T00:00:00Z',
      retired_at: null,
      retired_by: null,
      latest_revision: {
        ...draft,
        id: 'rev-2',
        revision: 2,
        activated_at: '2026-01-02T00:00:00Z',
        overall_timeout_ms: 45000,
        max_attempts: 4
      }
    };
    serve(routes({ 'GET /api/v1/routes/source-route': source, 'GET /api/v1/provider-models': { items: [] } }), [
      'read',
      'configure'
    ]);

    const { value: state } = mountState(() => new RouteDraftEditorState('', false, '', 'source-route'));
    await eventually(() => expect(state.slug).toBe('gpt-4o-prod-copy'));
    expect(state.isNew).toBe(true);
    expect(state.projectId).toBe('proj-1');
    expect(state.overallTimeoutMs).toBe(45000);
    expect(state.maxAttempts).toBe(4);
    expect(state.targets).toMatchObject([{ providerModelId: 'model-id' }]);
    expect(state.sync.dirty).toBe(false);
  });

  it.each(['missing', 'retired'] as const)(
    'shows QueryError without crashing the new route form when clone points to a %s route',
    async (kind) => {
      serve(
        routes({
          'GET /api/v1/routes/bad-clone':
            kind === 'missing'
              ? () => problem(404, 'Route not found')
              : {
                  id: 'bad-clone',
                  etag: 'etag-retired',
                  slug: 'legacy',
                  state: 'retired',
                  project_id: null,
                  project_name: null,
                  revision_count: 1,
                  created_at: '2026-01-01T00:00:00Z',
                  retired_at: '2026-01-02T00:00:00Z',
                  retired_by: 'owner',
                  latest_revision: { ...draft, id: 'rev-1', revision: 1, activated_at: '2026-01-01T00:00:00Z' }
                },
          'GET /api/v1/provider-models': { items: [] },
          'GET /api/v1/project-memberships': { items: [] }
        }),
        ['read', 'configure']
      );

      const { target } = mountWithState(RouteDraftEditor, { cloneId: 'bad-clone' });
      await eventually(() => expect(target.textContent).toContain('Could not load route to clone'));
      expect(target.querySelector('form')).not.toBeNull();
    }
  );

  it('shows Test in Playground header link for active published routes', async () => {
    serve(
      routes({
        'GET /api/v1/routes/active-route': {
          id: 'active-route',
          etag: 'etag-1',
          slug: 'gpt-4o-prod',
          state: 'active',
          project_id: null,
          project_name: null,
          revision_count: 1,
          created_at: '2026-01-01T00:00:00Z',
          retired_at: null,
          retired_by: null,
          latest_revision: { ...draft, id: 'rev-1', revision: 1, activated_at: '2026-01-01T00:00:00Z' }
        },
        'GET /api/v1/provider-models': { items: [] }
      }),
      ['read', 'configure']
    );

    const { target } = mountWithState(RouteDraftEditor, { routeId: 'active-route' });
    await eventually(() =>
      expect(target.querySelector('a[href$="/playground?route=gpt-4o-prod"]')?.textContent?.trim()).toBe(
        'Test in Playground'
      )
    );
    expect(document.title.startsWith('gpt-4o-prod · ')).toBe(true);
    expect(findButton(target, 'Connect')).toBeDefined();
  });

  it('opens the Connect quickstart dialog for active published routes and hides Connect on draft, new, and retired routes', async () => {
    serve(
      routes({
        'GET /api/v1/routes/active-route': {
          id: 'active-route',
          etag: 'etag-1',
          slug: 'gpt-4o-prod',
          state: 'active',
          project_id: null,
          project_name: null,
          revision_count: 1,
          created_at: '2026-01-01T00:00:00Z',
          retired_at: null,
          retired_by: null,
          latest_revision: { ...draft, id: 'rev-1', revision: 1, activated_at: '2026-01-01T00:00:00Z' }
        },
        'GET /api/v1/routes/retired-route': {
          id: 'retired-route',
          etag: 'etag-2',
          slug: 'old-route',
          state: 'retired',
          project_id: null,
          project_name: null,
          revision_count: 1,
          created_at: '2026-01-01T00:00:00Z',
          retired_at: '2026-01-02T00:00:00Z',
          retired_by: null,
          latest_revision: { ...draft, id: 'rev-2', revision: 1, activated_at: '2026-01-01T00:00:00Z' }
        },
        'GET /api/v1/routes/draft-id': () => problem(404, 'Missing route'),
        'GET /api/v1/route-drafts/draft-id': draft,
        'GET /api/v1/catalog': {
          items: [
            {
              id: 'gpt-4o-prod',
              samples: [
                {
                  sdk: 'openai',
                  operation: 'generation',
                  code: 'response = client.chat.completions.create(model="gpt-4o-prod", messages=[])'
                },
                { sdk: 'anthropic', operation: 'generation', code: 'client.messages.create(model="gpt-4o-prod")' }
              ]
            }
          ]
        },
        'GET /api/v1/provider-models': { items: [] }
      }),
      ['read', 'configure']
    );

    const activeView = mountWithState(RouteDraftEditor, { routeId: 'active-route' }, { attach: true });
    await eventually(() => expect(findButton(activeView.target, 'Connect')).toBeDefined());
    findButton(activeView.target, 'Connect')!.click();
    await eventually(() => expect(activeView.target.textContent).toContain('Connect to gpt-4o-prod'));
    await eventually(() => expect(activeView.target.querySelector('pre')?.textContent).toContain('gpt-4o-prod'));
    expect(activeView.target.querySelector('pre')?.textContent).toContain('$OLP_API_KEY');
    expect(activeView.target.textContent).toContain('Anthropic Python');
    await activeView.unmount();

    const newView = mountWithState(RouteDraftEditor, {}, { attach: true });
    expect(findButton(newView.target, 'Connect')).toBeUndefined();
    await newView.unmount();

    const draftView = mountWithState(RouteDraftEditor, { routeId: 'draft-id', draft: true }, { attach: true });
    await eventually(() => expect(draftView.target.textContent).toContain('Delete draft'));
    expect(findButton(draftView.target, 'Connect')).toBeUndefined();
    await draftView.unmount();

    const retiredView = mountWithState(RouteDraftEditor, { routeId: 'retired-route' }, { attach: true });
    await eventually(() => expect(document.title.startsWith('old-route · ')).toBe(true));
    expect(findButton(retiredView.target, 'Connect')).toBeUndefined();
    await retiredView.unmount();
  });

  it('sets document.title to New route on create views and Route while loading edit views', async () => {
    const pendingRoute = Promise.withResolvers<Response>();
    serve(
      routes({
        'GET /api/v1/routes/loading-route': () => pendingRoute.promise,
        'GET /api/v1/provider-models': { items: [] }
      }),
      ['read', 'configure']
    );

    const createView = mountWithState(RouteDraftEditor, {});
    expect(document.title.startsWith('New route · ')).toBe(true);
    await createView.unmount();

    mountWithState(RouteDraftEditor, { routeId: 'loading-route' });
    expect(document.title.startsWith('Route · ')).toBe(true);

    pendingRoute.resolve(json({ ...draft, id: 'loading-route', slug: 'loaded-slug', state: 'active' }));
    await eventually(() => expect(document.title.startsWith('loaded-slug · ')).toBe(true));
  });

  it('suggests active routes in the fallback datalist excluding the current route slug', async () => {
    serve(
      routes({
        'GET /api/v1/routes': {
          items: [
            { id: 'r1', slug: 'current-slug', state: 'active' },
            { id: 'r2', slug: 'backup-primary', state: 'active' },
            { id: 'r3', slug: 'retired-backup', state: 'retired' },
            { id: 'r4', slug: 'backup-secondary', state: 'active' }
          ]
        },
        'GET /api/v1/provider-models': { items: [] }
      }),
      ['read', 'configure']
    );

    const { value: state } = mountState(() => new RouteDraftEditorState());
    state.slug = 'current-slug';
    state.behavior.fallbacks.push({ route: '', on: ['exhausted'] });
    const { target } = mountWithState(RouteResilienceEditor, { editor: state });

    await eventually(() => {
      const options = [...target.querySelectorAll<HTMLOptionElement>('#fallback-route-suggestions option')].map(
        (opt) => opt.value
      );
      expect(options).toEqual(['backup-primary', 'backup-secondary']);
    });
    const fallbackInput = target.querySelector<HTMLInputElement>('input[list="fallback-route-suggestions"]');
    expect(fallbackInput).not.toBeNull();
  });
});

it('keeps a selected model available while paging a large inventory', async () => {
  const item = (id: string) => ({
    provider_id: 'connection',
    provider_name: 'Connection',
    available: true,
    model: { id, display_name: id, upstream_model: id, capabilities: [{ operation: 'generation' }] }
  });
  let reads = 0;
  serve(
    routes({
      'GET /api/v1/provider-models': (request) => {
        reads++;
        const params = new URL(request.url).searchParams;
        if (params.get('model_ids') === 'picked') return { items: [item('picked')] };
        if (params.get('cursor') === 'next') return { items: [item('other')] };
        return { items: [item('picked')], next_cursor: 'next' };
      }
    }),
    ['read', 'configure']
  );
  const { value: state } = mountState(() => new RouteDraftEditorState());
  await eventually(() => expect(state.modelOptions.map((model) => model.id)).toEqual(['picked']));
  expect(reads).toBe(1);
  state.targets[0].providerModelId = 'picked';
  state.modelPages.cursor = 'next';
  flushSync();
  await eventually(() => expect(state.modelOptions.map((model) => model.id).sort()).toEqual(['other', 'picked']));
  expect(state.targets[0].providerModelId).toBe('picked');
});

it('moves focus when removing fallbacks and selectors in RouteResilienceEditor', async () => {
  serve(routes({ 'GET /api/v1/routes': { items: [] }, 'GET /api/v1/provider-models': { items: [] } }), [
    'read',
    'configure'
  ]);

  const { value: state } = mountState(() => new RouteDraftEditorState(), { attach: true });
  state.behavior.fallbacks.push({ route: 'backup-a', on: ['exhausted'] }, { route: 'backup-b', on: ['exhausted'] });
  state.selectorsText = JSON.stringify([
    { id: 'sel_1', target: { route: 'backup-a' } },
    { id: 'sel_2', target: { route: 'backup-b' } }
  ]);
  const { target } = mountWithState(RouteResilienceEditor, { editor: state }, { attach: true });

  const removeFallback2 = target.querySelector<HTMLButtonElement>('button[aria-label="Remove fallback 2"]')!;
  removeFallback2.focus();
  removeFallback2.click();
  await tick();
  expect(document.activeElement).toBe(target.querySelector('button[aria-label="Remove fallback 1"]'));

  const removeFallback1 = target.querySelector<HTMLButtonElement>('button[aria-label="Remove fallback 1"]')!;
  removeFallback1.focus();
  removeFallback1.click();
  await tick();
  expect(document.activeElement).toBe(findButton(target, 'Add fallback'));

  const removeSelector2 = target.querySelector<HTMLButtonElement>('button[aria-label="Remove selector 2"]')!;
  removeSelector2.focus();
  removeSelector2.click();
  await tick();
  expect(document.activeElement).toBe(target.querySelector('button[aria-label="Remove selector 1"]'));

  const removeSelector1 = target.querySelector<HTMLButtonElement>('button[aria-label="Remove selector 1"]')!;
  removeSelector1.focus();
  removeSelector1.click();
  await tick();
  expect(document.activeElement).toBe(findButton(target, 'Add selector'));
});

it('adds, edits, and removes attribution predicates in RouteResilienceEditor', async () => {
  serve(routes({ 'GET /api/v1/routes': { items: [] }, 'GET /api/v1/provider-models': { items: [] } }), [
    'read',
    'configure'
  ]);

  const { value: state } = mountState(() => new RouteDraftEditorState(), { attach: true });
  state.selectorsText = JSON.stringify([{ id: 'enterprise', when: {}, tags: ['premium'] }]);
  const { target } = mountWithState(RouteResilienceEditor, { editor: state }, { attach: true });

  const addAttribution = target.querySelector<HTMLButtonElement>('[data-add-attribution]')!;
  addAttribution.click();
  await tick();

  const keyInput = target.querySelector<HTMLInputElement>('input[placeholder="tier"]')!;
  const valuesInput = target.querySelector<HTMLInputElement>('input[placeholder="enterprise, pro"]')!;
  keyInput.value = 'tier';
  keyInput.dispatchEvent(new Event('input', { bubbles: true }));
  valuesInput.value = 'enterprise, pro';
  valuesInput.dispatchEvent(new Event('input', { bubbles: true }));
  await tick();

  expect(JSON.parse(state.selectorsText)).toEqual([
    { id: 'enterprise', when: { attribution: { tier: ['enterprise', 'pro'] } }, tags: ['premium'] }
  ]);

  const removeAttribution = target.querySelector<HTMLButtonElement>(
    'button[aria-label="Remove attribution label 1 for selector 1"]'
  )!;
  removeAttribution.focus();
  removeAttribution.click();
  await tick();

  expect(JSON.parse(state.selectorsText)).toEqual([{ id: 'enterprise', when: {}, tags: ['premium'] }]);
  expect(document.activeElement).toBe(target.querySelector('[data-add-attribution]'));
});

it('moves focus to an adjacent remove button and then to the remaining model select in RouteTargets', async () => {
  serve(
    routes({
      'GET /api/v1/provider-models': {
        items: [
          {
            provider_id: 'conn-1',
            provider_name: 'OpenAI',
            available: true,
            model: { id: 'm1', display_name: 'GPT-4.1', upstream_model: 'gpt-4.1', capabilities: [] }
          }
        ]
      }
    }),
    ['read', 'configure']
  );

  const { value: state } = mountState(() => new RouteDraftEditorState(), { attach: true });
  await eventually(() => expect(state.providerModels.isSuccess).toBe(true));
  state.addTarget();
  state.addTarget();
  flushSync();

  const { target } = mountWithState(RouteTargets, { editor: state }, { attach: true });

  const removeTarget3 = target.querySelector<HTMLButtonElement>('button[aria-label="Remove target 3"]')!;
  removeTarget3.focus();
  removeTarget3.click();
  await tick();
  expect(document.activeElement).toBe(target.querySelector('button[aria-label="Remove target 2"]'));

  const removeTarget2 = target.querySelector<HTMLButtonElement>('button[aria-label="Remove target 2"]')!;
  removeTarget2.focus();
  removeTarget2.click();
  await tick();
  expect(target.querySelector('.remove-target')).toBeNull();
  expect(document.activeElement).toBe(target.querySelector('ol.targets select'));
});

it('shows wildcard /* guidance on Model slug and inline notices in Route and Targets cards', async () => {
  serve(routes({ 'GET /api/v1/provider-models': { items: [] }, 'GET /api/v1/project-memberships': { items: [] } }), [
    'read',
    'configure'
  ]);

  const { target } = mountWithState(RouteDraftEditor, {}, { attach: true });
  await eventually(() => expect(target.querySelector('form')).not.toBeNull());

  const slugInput = target.querySelector<HTMLInputElement>('input[autocomplete="off"]')!;
  expect(target.textContent).toContain('End with /* for a wildcard prefix route');
  expect(target.querySelector('[data-testid="route-wildcard-notice"]')).toBeNull();
  expect(target.querySelector('[data-testid="targets-wildcard-notice"]')).toBeNull();

  slugInput.value = 'team/chat/*';
  slugInput.dispatchEvent(new Event('input', { bubbles: true }));
  flushSync();

  const routeNotice = target.querySelector('[data-testid="route-wildcard-notice"]');
  const targetsNotice = target.querySelector('[data-testid="targets-wildcard-notice"]');
  expect(routeNotice?.textContent).toContain('team/chat/');
  expect(routeNotice?.textContent).toContain('team/chat/gpt-4o');
  expect(targetsNotice?.textContent).toContain('team/chat/');

  slugInput.value = 'team/chat/exact';
  slugInput.dispatchEvent(new Event('input', { bubbles: true }));
  flushSync();

  expect(target.querySelector('[data-testid="route-wildcard-notice"]')).toBeNull();
  expect(target.querySelector('[data-testid="targets-wildcard-notice"]')).toBeNull();
});
