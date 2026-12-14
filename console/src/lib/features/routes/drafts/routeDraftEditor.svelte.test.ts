import { templateFor } from '#lib/requestTemplates.js';
import { providerModel } from '#lib/features/providers/test/fixtures.js';
import { routingDecision } from '#lib/features/routes/test/fixtures.js';
import type { OperationDialect } from '#lib/features/routes/routing/inspectionDialects.js';
import RouteDraftEditor from './RouteDraftEditor.svelte';
import RoutePublishPanel from './RoutePublishPanel.svelte';
import RouteRevisionHistory from '#lib/features/routes/revisions/RouteRevisionHistory.svelte';
import { afterEach, describe, expect, it, onTestFinished, vi } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountState, mountWithState, setFieldValue } from '#test/mount.js';
import type { RouteActivation, RouteDraft, RouteSimulation } from '#lib/features/routes/api.js';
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

const preview: RouteSimulation = {
  deterministic_seed: 'seed',
  mode: 'streaming',
  operation: 'generation',
  surface: 'openai',
  targets: [],
  selectors: [],
  affinity: null,
  legs: [],
  fallbacks: []
};

const activation: RouteActivation = {
  draft_etag: 'version-2',
  revision: 3,
  revision_id: 'revision-id',
  route_id: 'route-id',
  runtime_generation: { id: 'generation-id', sequence: 4 }
};

function serveEditor(dialects: OperationDialect[] = [], inventoryUnavailable = false) {
  const load = vi.fn(() => json(draft));
  const replace = vi.fn(async (request: Request) => {
    expect(request.headers.get(versionHeader)).toBe(`"${draft.etag}"`);
    expect(await request.json()).toMatchObject({
      slug: 'updated',
      operations: ['generation'],
      targets: [{ provider_model_id: 'model-id' }]
    });
    return json({ ...draft, slug: 'updated', etag: 'version-2' });
  });
  const activate = vi.fn((request: Request) => {
    expect(request.headers.get(versionHeader)).toBe(`"${draft.etag}"`);
    expect(request.headers.get(requestHeader)).toBeTruthy();
    load.mockReturnValue(json({ ...draft, etag: activation.draft_etag }));
    return json(activation);
  });
  const simulate = vi.fn(async (request: Request) => {
    expect(await request.json()).toMatchObject({
      operation: 'generation',
      surface: 'openai',
      mode: 'streaming',
      seed: 'setup-preview',
      preferences: {}
    });
    return json(preview);
  });
  serve(
    routes({
      'GET /api/v1/operation-dialects': { items: dialects },
      'GET /api/v1/provider-models': () =>
        inventoryUnavailable ? problem(503, 'Model inventory unavailable') : { items: [] },
      [`POST /api/v1/route-drafts/${draft.id}/activate`]: (request) => activate(request),
      [`POST /api/v1/route-drafts/${draft.id}/simulate`]: (request) => simulate(request),
      [`PUT /api/v1/route-drafts/${draft.id}`]: (request) => replace(request),
      [`GET /api/v1/route-drafts/${draft.id}`]: () => load()
    }),
    ['read', 'configure']
  );
  return { load, replace, simulate, activate };
}

it('keeps saved targets and draft actions usable when the model inventory fails', async () => {
  const { load, replace } = serveEditor([], true);
  load.mockImplementation(() => json({ ...draft, route_id: activation.route_id }));
  const { target } = mountWithState(RouteDraftEditor, { draftId: draft.id }, { attach: true });
  await eventually(() => expect(target.textContent).toContain('Target selection is unavailable'));
  const modelSelect = findControl(target, 'Provider model', HTMLSelectElement);
  expect(modelSelect).toMatchObject({ disabled: true, value: 'model-id' });
  expect(modelSelect?.textContent).toContain('Provider');
  expect(target.textContent).not.toContain('No selected operation has a certified tuple');
  expect(findButton(target, 'Simulate order')?.disabled).toBe(false);
  expect(target.textContent).toContain('management server');
  expect(target.querySelector('nav a[href$="/routes/route-id/revisions"]')?.textContent?.trim()).toBe(
    'Revision history'
  );

  const slug = findControl(target, 'Public model slug');
  expect(slug.value).toBe('example');
  setFieldValue(slug, 'updated');
  expect(findButton(target, 'Save draft')?.disabled).toBe(false);
  findButton(target, 'Save draft')?.click();
  await eventually(() => expect(replace).toHaveBeenCalledOnce());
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
  if (draftId) expect(draftLink?.getAttribute('href')).toMatch(/\/routes\/draft-id$/);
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
  const { value: state } = mountState(() => new RouteDraftEditorState(() => draft.id));
  await eventually(() => expect(state.slug).toBe(draft.slug));
  return state;
}

describe('route draft editor', () => {
  it('creates and activates a new route in one click', async () => {
    const activate = vi.fn<(request: Request) => Response>(() => json(activation));
    serve(
      routes({
        'GET /api/v1/provider-models': {
          items: [{ provider_id: 'provider', provider_name: 'Provider', model: providerModel({ enabled: true }) }]
        },
        'POST /api/v1/route-drafts': draft,
        [`POST /api/v1/route-drafts/${draft.id}/activate`]: activate
      }),
      ['read', 'configure']
    );
    const { target } = mountWithState(RouteDraftEditor, {}, { attach: true });
    await eventually(() => expect(findButton(target, 'Add target')?.disabled).toBe(false));
    clickButton(target, 'Add target');
    clickButton(target, 'Save & Activate');
    await eventually(() => expect(activate).toHaveBeenCalledOnce());
    expect(activate.mock.calls[0][0].headers.get(versionHeader)).toBe('"version-1"');
  });

  it('locks a new draft while creating it and restores editing on failure', async () => {
    const pending = Promise.withResolvers<Response>();
    const create = vi.fn(() => pending.promise);
    serve(
      routes({
        'GET /api/v1/provider-models': {
          items: [{ provider_id: 'provider', provider_name: 'Provider', model: providerModel({ enabled: true }) }]
        },
        'GET /api/v1/cache/statistics': {
          configured: true,
          requests: 10,
          hits: 7,
          misses: 2,
          bypasses: 1,
          avoided_costs: []
        },
        'POST /api/v1/route-drafts': create
      }),
      ['read', 'configure']
    );
    const { target } = mountWithState(RouteDraftEditor, {}, { attach: true });
    await eventually(() => expect(findButton(target, 'Add target')?.disabled).toBe(false));
    clickButton(target, 'Add target');
    const slug = findControl(target, 'Public model slug');
    const cache = findControl(target, 'Response cache', HTMLSelectElement);
    setFieldValue(slug, 'pending-route');
    setFieldValue(cache, 'exact');
    clickButton(target, 'Create draft');
    await eventually(() => expect(create).toHaveBeenCalledOnce());

    expect(slug.matches(':disabled')).toBe(true);
    expect(findControl(target, 'Weight').matches(':disabled')).toBe(true);
    expect(findButton(target, 'Add target')?.matches(':disabled')).toBe(true);
    expect(cache.matches(':disabled')).toBe(true);
    expect(findControl(target, 'Lifetime (seconds)').matches(':disabled')).toBe(true);
    expect(findButton(target, 'Refresh cache statistics')?.matches(':disabled')).toBe(false);
    clickButton(target, 'Refresh cache statistics');
    await eventually(() => expect(target.textContent).toContain('Last 30 days: 7 hits'));

    pending.resolve(problem(422, 'Choose another slug'));
    await eventually(() => expect(slug.matches(':disabled')).toBe(false));
    expect(slug.value).toBe('pending-route');
    expect(cache.matches(':disabled')).toBe(false);
    expect(cache.value).toBe('exact');
    expect(findButton(target, 'Create draft')?.disabled).toBe(false);
  });

  it('hydrates a draft and maintains operation choices', async () => {
    serveEditor();
    const state = await editor();
    expect(state.targets).toMatchObject([{ providerModelId: 'model-id' }]);
    expect(state.hasUnsavedChanges).toBe(false);

    state.toggleOperation('embeddings', true);
    state.toggleOperation('embeddings', true);
    flushSync();

    expect(state.operations).toEqual(['generation', 'embeddings']);
    expect(state.hasUnsavedChanges).toBe(true);
    state.toggleOperation('embeddings', false);
    expect(state.operations).toEqual(['generation']);
  });

  it('saves edits using the loaded version and clears the unsaved state', async () => {
    const { replace } = serveEditor();
    const state = await editor();
    await state.save(draft);
    expect(lastToast()).toBe('No unsaved changes.');
    expect(replace).not.toHaveBeenCalled();

    state.slug = 'updated';
    state.touch();
    await state.save(draft);
    flushSync();

    expect(replace).toHaveBeenCalledOnce();
    expect(state.hasUnsavedChanges).toBe(false);
    expect(state.sync.snapshotEtag).toBe('version-2');
    expect(lastToast()).toContain('Draft saved');
  });

  it('preserves edits made while a save is in flight', async () => {
    const { replace } = serveEditor();
    const state = await editor();
    const pending = Promise.withResolvers<Response>();
    replace.mockImplementationOnce(() => pending.promise);
    state.slug = 'first-edit';
    state.touch();
    const saving = state.save(draft);
    await eventually(() => expect(replace).toHaveBeenCalledOnce());

    state.slug = 'later-edit';
    state.touch();
    pending.resolve(json({ ...draft, slug: 'first-edit', etag: 'version-2' }));
    await saving;
    flushSync();

    expect(state.slug).toBe('later-edit');
    expect(state.hasUnsavedChanges).toBe(true);
    expect(lastToast()).toBe('Draft saved. You have additional unsaved changes.');
    expect(state.sync.snapshotEtag).toBe('version-2');
  });

  it('retains local edits and reports a conflict when the saved version is stale', async () => {
    const { replace } = serveEditor();
    const state = await editor();
    replace.mockImplementationOnce(() =>
      Promise.resolve(
        json({ type: 'https://openllmproxy.dev/problems/etag_mismatch', title: 'The draft changed', status: 412 }, 412)
      )
    );
    state.slug = 'local';
    state.touch();

    await state.save(draft);
    flushSync();

    expect(state.slug).toBe('local');
    expect(state.hasUnsavedChanges).toBe(true);
    expect(state.concurrentNotice).toBe('conflict');
    replace.mockResolvedValueOnce(json({ ...draft, slug: 'local', etag: 'new' }));
    await state.overwrite();
    expect(replace.mock.calls[1][0].headers.has(versionHeader)).toBe(false);
    expect(await replace.mock.calls[1][0].json()).toMatchObject({ slug: 'local' });
    expect(state.concurrentNotice).toBeNull();
  });

  it('activates a saved draft and reports its published revision', async () => {
    const { activate } = serveEditor();
    const state = await editor();
    await state.activate(draft);
    flushSync();
    expect(activate).toHaveBeenCalledOnce();
    expect(state.activation).toEqual(activation);
    expect(lastToast()).toBe('Route activated as revision 3 in runtime generation 4.');
  });

  it('saves edits before activation and stops when saving fails', async () => {
    const { replace, activate } = serveEditor();
    const state = await editor();
    state.slug = 'updated';
    state.touch();
    replace.mockResolvedValueOnce(problem(422, 'Invalid draft'));
    await state.activate(draft);
    expect(activate).not.toHaveBeenCalled();
    activate.mockReturnValueOnce(json(activation));
    await state.activate(draft);
    expect(activate).toHaveBeenCalledOnce();
    expect(activate.mock.calls[0][0].headers.get(versionHeader)).toBe('"version-2"');
    expect(state.activation).toEqual(activation);
  });

  it('saves policy and draft edits before simulation', async () => {
    const policyPath = '/api/v1/routing-policies/route-draft/' + draft.id;
    const policy = { etag: 'policy', policy: { defaults: { allow_fallbacks: false } } };
    const savePolicy = vi.fn(() => policy);
    const replace = vi.fn<(request: Request) => Response>(() => json({ ...draft, slug: 'changed', etag: 'edited' }));
    const simulate = vi.fn(() => preview);
    serve(
      routes({
        ['GET ' + policyPath]: () => (savePolicy.mock.calls.length ? policy : { etag: draft.etag, policy: {} }),
        ['PUT ' + policyPath]: savePolicy,
        ['GET /api/v1/route-drafts/' + draft.id]: () => ({
          ...draft,
          etag: savePolicy.mock.calls.length ? 'policy' : draft.etag
        }),
        ['PUT /api/v1/route-drafts/' + draft.id]: replace,
        ['POST /api/v1/route-drafts/' + draft.id + '/simulate']: simulate,
        'GET /api/v1/provider-models': { items: [] },
        'GET /api/v1/operation-dialects': { items: [] }
      }),
      ['read', 'configure']
    );
    const { target } = mountWithState(RouteDraftEditor, { draftId: draft.id }, { attach: true });
    await eventually(() => expect(findButton(target, 'Save routing policy')?.disabled).toBe(false));
    setFieldValue(findControl(target, 'Public model slug'), 'changed');
    setFieldValue(
      findControl(target, 'Policy configuration', HTMLTextAreaElement),
      '{"defaults":{"allow_fallbacks":false}}'
    );
    clickButton(target, 'Simulate order');
    await eventually(() => expect(simulate).toHaveBeenCalledOnce());
    expect(savePolicy).toHaveBeenCalledBefore(replace);
    expect(replace).toHaveBeenCalledBefore(simulate);
    expect(replace.mock.calls[0][0].headers.get(versionHeader)).toBe('"policy"');
    expect(await replace.mock.calls[0][0].json()).toMatchObject({ slug: 'changed' });
  });

  it('rejects a non-object simulation request before sending it', async () => {
    const { simulate } = serveEditor();
    const state = await editor();
    state.simulationRequestJson = '[]';
    await state.simulate(draft);
    expect(simulate).not.toHaveBeenCalled();
    expect(state.errorMessage).toBe('The native request must be a JSON object.');
  });

  it('keeps local edits when a newer draft arrives and reloads on request', async () => {
    const { load } = serveEditor();
    const state = await editor();
    state.slug = 'local';
    state.touch();
    const remote = { ...draft, slug: 'remote', etag: 'version-2' };
    state.queryClient.setQueryData(routeKeys.draft(draft.id), remote);
    flushSync();

    expect(state.slug).toBe('local');
    expect(state.concurrentNotice).toBe('newer');
    load.mockImplementation(() => json(remote));
    await state.reload();
    flushSync();
    await eventually(() => expect(state.slug).toBe('remote'));
    expect(state.hasUnsavedChanges).toBe(false);
    expect(state.concurrentNotice).toBeNull();
  });

  async function simulateOrder(result: RouteSimulation) {
    const { simulate } = serveEditor();
    simulate.mockResolvedValueOnce(json(result));
    const { target } = mountWithState(RouteDraftEditor, { draftId: draft.id }, { attach: true });
    await eventually(() => expect(findButton(target, 'Simulate order')?.disabled).toBe(false));
    clickButton(target, 'Simulate order');
    await eventually(() => expect(target.textContent).toContain('Attempt explanation'));
    return target.querySelector('[aria-labelledby="simulation-heading"]')?.textContent?.replace(/\s+/g, ' ');
  }

  it('shows the selector miss and session affinity before the delegated route attempt', async () => {
    const explanation = await simulateOrder({
      ...preview,
      selectors: [{ id: 'delegate', matched: true, outcome: 'matched', label: null }],
      legs: [
        {
          route: 'regional',
          via: 'selector',
          selectors: [{ id: 'large', matched: false, outcome: 'not_matched', label: null }],
          affinity: { source: 'label', label: 'thread', session: false },
          decisions: [routingDecision({ attempt: 1 })]
        }
      ]
    });
    expect(explanation).toMatch(/delegate matched.*Delegated to regional.*large not matched/);
    expect(explanation).toMatch(/large not matched.*Session affinity by label thread:.*no session key.*Attempt 1/);
    expect(explanation).not.toContain('No eligible attempt');
  });

  it.each([
    { outcome: 'planned', attempt: 1, notices: 0 },
    { outcome: 'no_eligible_targets', attempt: null, notices: 1 }
  ])('reports plan eligibility once for fallback outcome $outcome', async ({ outcome, attempt, notices }) => {
    const excluded = routingDecision({ eligible: false, attempt: null, reason: 'context_length_exceeded' });
    const fallback = attempt === null ? excluded : routingDecision({ attempt, context_window: undefined });
    const explanation = await simulateOrder({
      ...preview,
      targets: [{ provider_name: 'Primary', decision: excluded }],
      legs: [{ via: 'fallback', route: 'backup', selectors: [], affinity: null, decisions: [fallback] }],
      fallbacks: [{ from: draft.slug, route: 'backup', conditions: ['context_window'], outcome }]
    });
    expect(explanation).toMatch(/Excluded · Primary.*Context length exceeded.*Falls back to backup/);
    expect(explanation).toContain(`${attempt === null ? 'Excluded' : 'Attempt 1'} · ${fallback.provider_id}`);
    expect(explanation?.match(/No eligible attempt/g) ?? []).toHaveLength(notices);
  });

  it('only simulates saved drafts and clears the preview after edits', async () => {
    const { simulate } = serveEditor();
    const state = await editor();
    await state.simulate(draft);
    expect(state.simulation).toEqual(preview);
    expect(simulate).toHaveBeenCalledOnce();

    state.touch();
    flushSync();
    expect(state.simulation).toBeNull();
    await state.simulate(draft);
    expect(simulate).toHaveBeenCalledOnce();
  });
});

it.each([
  { key: 'legacy-completions', surface: 'openai', mode: 'streaming' },
  { key: 'legacy-completions', surface: 'openai', mode: 'unary' },
  { key: 'generation-multiturn', surface: 'openai', mode: 'streaming' },
  { key: 'anthropic-messages', surface: 'anthropic', mode: 'streaming' },
  { key: 'gemini-generate', surface: 'gemini', mode: 'streaming' },
  { key: 'cohere-typed-embeddings', surface: 'native', mode: 'unary' }
])('submits a compatible $mode simulation for $key', async ({ key, surface, mode }) => {
  const template = templateFor(key);
  expect(template).toBeDefined();
  if (!template) return;
  const dialect = template.inspectDialect ?? template.nativeDialect ?? '';
  const registered: OperationDialect[] = template.nativeDialect
    ? [
        {
          id: dialect,
          revision: '1',
          operation: template.operation,
          operation_revision: '1',
          surface,
          mode: 'unary',
          label: template.label,
          request_schema: {},
          result_schema: {},
          documentation: '',
          evidence: ''
        }
      ]
    : [];
  const { load, simulate } = serveEditor(registered);
  const current = { ...draft, operations: [template.operation] };
  load.mockImplementation(() => json(current));
  const state = await editor();
  await eventually(() => expect(state.dialects.isSuccess).toBe(true));
  state.simulationSurface = template.surface ?? 'openai';
  state.simulationMode = mode;
  const target = document.createElement('div');
  const panel = mount(RoutePublishPanel, { target, props: { editor: state } });
  onTestFinished(() => unmount(panel));
  flushSync();
  const example = target.querySelector<HTMLSelectElement>('#simulation-example');
  expect(example).not.toBeNull();
  if (!example) return;
  setFieldValue(example, key, 'change');
  const result = { ...preview, operation: template.operation, surface, mode };
  simulate.mockImplementationOnce(async () => json(result));
  await state.simulate(current);
  expect(simulate).toHaveBeenCalledOnce();
  const submitted = await simulate.mock.calls[0][0].json();
  expect(submitted).toMatchObject({
    surface,
    mode,
    ...(dialect ? { dialect } : {}),
    request: { ...template.request, ...('model' in template.request ? { model: current.slug } : {}) }
  });
  if (template.operation === 'generation' && surface !== 'gemini') {
    expect(Boolean(submitted.request.stream)).toBe(mode === 'streaming');
  }
  expect(state.simulation).toEqual(result);
});
