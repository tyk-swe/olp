import { providerModel } from '#lib/features/providers/test/fixtures.js';
import RouteDraftEditor from './RouteDraftEditor.svelte';
import RouteRevisionHistory from '#lib/features/routes/revisions/RouteRevisionHistory.svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountState, mountWithState, setFieldValue } from '#test/mount.js';
import type { RouteActivation, RouteDraft } from '#lib/features/routes/api.js';
import { ifMatch, createHeaders } from '#lib/management/http.js';
import { routeKeys } from '#lib/domain/routes/api.js';
import { toasts } from '#lib/components/toasts.svelte.js';
import { emptyBehavior } from './routeBehavior.js';
import { RouteDraftEditorState } from './routeDraftEditor.svelte.js';

vi.mock('$app/navigation', () => ({ beforeNavigate: vi.fn(), goto: vi.fn() }));
afterEach(() => toasts.clear());
const [versionHeader] = Object.keys(ifMatch('version'));
const [requestHeader] = Object.keys(createHeaders('request'));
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

const published = {
  id: activation.route_id,
  slug: draft.slug,
  state: 'active',
  etag: 'published-etag',
  draft_id: draft.id,
  latest_revision: { ...draft, revision: 3, operations: ['embeddings'] }
};

const inventory = {
  items: [
    {
      provider_id: 'provider',
      available: true,
      provider_name: 'Provider',
      model: providerModel({
        enabled: true,
        capabilities: [{ operation: 'embeddings', surface: 'openai', mode: 'unary', source: 'declared' }]
      })
    },
    {
      provider_id: 'provider',
      provider_name: 'Provider',
      available: false,
      model: providerModel({ id: 'pending', enabled: true })
    }
  ]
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

it('opens a draft by its old URL and preserves stored targets when inventory fails', async () => {
  const { activate } = serveEditor();
  const { target } = mountWithState(RouteDraftEditor, { routeId: draft.id }, { attach: true });
  await eventually(() => expect(target.textContent).toContain('Target selection is unavailable'));
  const select = findControl(target, 'Provider model', HTMLSelectElement);
  expect(select).toMatchObject({ disabled: true, value: 'model-id' });
  expect(select.textContent).toContain('Provider');
  setFieldValue(findControl(target, 'Model slug'), 'updated');
  clickButton(target, 'Save & publish');
  await eventually(() => expect(activate).toHaveBeenCalledOnce());
  expect(activate.mock.calls[0][0].headers.get(versionHeader)).toBe('"version-1"');
  expect(await activate.mock.calls[0][0].json()).toMatchObject({
    slug: 'updated',
    targets: [{ provider_model_id: 'model-id' }]
  });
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
  it('publishes a preselected model with its suggested slug and operations', async () => {
    const create = vi.fn<(request: Request) => Response>(() => json(published, 201));
    serve(routes({ 'GET /api/v1/provider-models': inventory, 'POST /api/v1/routes': create }), ['read', 'configure']);
    const { target } = mountWithState(RouteDraftEditor, { modelId: 'model' }, { attach: true });
    await eventually(() => expect(findControl(target, 'Model slug').value).toBe('fixture'));
    const picker = findControl(target, 'Provider model', HTMLSelectElement);
    expect(picker.value).toBe('model');
    expect(picker.querySelector('option[value="pending"]')).toBeNull();
    clickButton(target, 'Save & publish');
    await eventually(() => expect(lastToast()).toContain('revision 3'));
    expect(create).toHaveBeenCalledOnce();
    const request = create.mock.calls[0][0];
    expect(request.headers.get(requestHeader)).toBeTruthy();
    expect(await request.json()).toMatchObject({
      slug: 'fixture',
      operations: ['embeddings'],
      targets: [{ provider_id: 'provider', provider_model: 'fixture' }]
    });
  });

  it('keeps the new route open without publishing when inventory fails', async () => {
    const create = vi.fn(() => json(published, 201));
    serve(
      routes({
        'GET /api/v1/provider-models': () => problem(503, 'Model inventory unavailable'),
        'POST /api/v1/routes': create
      }),
      ['read', 'configure']
    );
    const { target } = mountWithState(RouteDraftEditor, { modelId: 'model' }, { attach: true });
    await eventually(() => expect(target.textContent).toContain('Target selection is unavailable'));
    setFieldValue(findControl(target, 'Model slug'), 'custom');
    clickButton(target, 'Save & publish');
    await eventually(() => expect(target.textContent).toContain('Choose an available provider model'));
    expect(findControl(target, 'Model slug').value).toBe('custom');
    expect(create).not.toHaveBeenCalled();
  });

  it('updates the published revision with its own ETag even when a draft exists', async () => {
    const update = vi.fn<(request: Request) => Response>(() => json(published));
    const loadDraft = vi.fn(() => json(draft));
    serve(
      routes({
        'GET /api/v1/routes/route-id': published,
        'PUT /api/v1/routes/route-id': update,
        'GET /api/v1/route-drafts/draft-id': loadDraft
      }),
      ['read', 'configure']
    );
    const { target } = mountWithState(RouteDraftEditor, { routeId: published.id }, { attach: true });
    await eventually(() => expect(findControl(target, 'Model slug').value).toBe(draft.slug));
    expect(findControl(target, 'Model slug').readOnly).toBe(true);
    setFieldValue(findControl(target, 'Max attempts'), '4');
    clickButton(target, 'Save & publish');
    await eventually(() => expect(update).toHaveBeenCalledOnce());
    expect(loadDraft).not.toHaveBeenCalled();
    const request = update.mock.calls[0][0];
    expect(request.headers.get(versionHeader)).toBe('"published-etag"');
    expect(request.headers.get(requestHeader)).toBeTruthy();
    expect(await request.json()).toMatchObject({
      slug: draft.slug,
      max_attempts: 4,
      operations: ['embeddings'],
      targets: [{ provider_model_id: 'model-id', timeout_ms: 10000 }]
    });
  });

  it('keeps explicit operation choices when the operator selects another model', async () => {
    serve(routes({ 'GET /api/v1/provider-models': inventory }), ['read', 'configure']);
    const { target } = mountWithState(RouteDraftEditor, {}, { attach: true });
    await eventually(() => expect(findButton(target, 'Add target')?.disabled).toBe(false));
    const generation = findControl(target, 'Text generation');
    expect(generation.checked).toBe(true);
    findControl(target, 'Embeddings').click();
    flushSync();
    setFieldValue(findControl(target, 'Provider model', HTMLSelectElement), 'model');
    expect(generation.checked).toBe(true);
    expect(findControl(target, 'Embeddings').checked).toBe(true);
    clickButton(target, 'Add target');
    expect(findControl(target, 'Priority').value).toBe('1');
    expect(findControl(target, 'Weight').value).toBe('100');
  });

  it('locks a new route while creating it and restores editing on failure', async () => {
    const pending = Promise.withResolvers<Response>();
    const create = vi.fn(() => pending.promise);
    serve(
      routes({
        'GET /api/v1/provider-models': {
          items: [
            {
              provider_id: 'provider',
              available: true,
              provider_name: 'Provider',
              model: providerModel({ enabled: true })
            }
          ]
        },
        'POST /api/v1/routes': create
      }),
      ['read', 'configure']
    );
    const { target } = mountWithState(RouteDraftEditor, {}, { attach: true });
    await eventually(() => expect(findButton(target, 'Add target')?.disabled).toBe(false));
    const model = findControl(target, 'Provider model', HTMLSelectElement);
    expect(model.value).toBe('');
    expect(target.textContent).not.toContain('Weight');
    setFieldValue(model, 'model');
    const slug = findControl(target, 'Model slug');
    const cache = findControl(target, 'Response cache', HTMLSelectElement);
    setFieldValue(slug, 'pending-route');
    setFieldValue(cache, 'exact');
    clickButton(target, 'Save & publish');
    await eventually(() => expect(create).toHaveBeenCalledOnce());

    expect(slug.matches(':disabled')).toBe(true);
    expect(model.matches(':disabled')).toBe(true);
    expect(findButton(target, 'Add target')?.matches(':disabled')).toBe(true);
    expect(cache.matches(':disabled')).toBe(true);
    expect(findControl(target, 'Lifetime (seconds)').matches(':disabled')).toBe(true);
    pending.resolve(problem(422, 'Choose another slug'));
    await eventually(() => expect(slug.matches(':disabled')).toBe(false));
    expect(slug.value).toBe('pending-route');
    expect(cache.matches(':disabled')).toBe(false);
    expect(cache.value).toBe('exact');
    expect(findButton(target, 'Save & publish')?.disabled).toBe(false);
  });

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

  it('retains local edits and reports a conflict when the saved version is stale', async () => {
    const { activate } = serveEditor();
    const state = await editor();
    activate.mockReturnValueOnce(
      json({ type: 'https://openllmproxy.dev/problems/etag_mismatch', title: 'The draft changed', status: 412 }, 412)
    );
    state.slug = 'local';
    state.touch();

    await state.save();
    flushSync();

    expect(state.slug).toBe('local');
    expect(state.sync.dirty).toBe(true);
    expect(state.concurrentNotice).toBe('conflict');
    await state.overwrite();
    expect(activate.mock.calls[1][0].headers.has(versionHeader)).toBe(false);
    expect(await activate.mock.calls[1][0].json()).toMatchObject({ slug: 'local' });
    expect(state.concurrentNotice).toBeNull();
  });

  it('activates a saved draft and reports its published revision', async () => {
    const { activate } = serveEditor();
    const state = await editor();
    await state.save();
    flushSync();
    expect(activate).toHaveBeenCalledOnce();
    expect(activate.mock.calls[0][0].body).toBeNull();
    expect(lastToast()).toContain('revision 3');
  });

  it('keeps local edits when a newer draft arrives and reloads on request', async () => {
    const { load } = serveEditor();
    const state = await editor();
    state.slug = 'local';
    state.touch();
    const remote = { ...draft, slug: 'remote', etag: 'version-2' };
    load.mockImplementation(() => json(remote));
    await state.draft.refetch();
    flushSync();

    expect(state.slug).toBe('local');
    expect(state.concurrentNotice).toBe('newer');
    await state.reload();
    flushSync();
    await eventually(() => expect(state.slug).toBe('remote'));
    expect(state.sync.dirty).toBe(false);
    expect(state.concurrentNotice).toBeNull();
  });
});
