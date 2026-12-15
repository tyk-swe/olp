import type { beforeNavigate } from '$app/navigation';
import { flushSync } from 'svelte';
import { afterEach, describe, expect, it, onTestFinished, vi } from 'vitest';
import { emptyCursorHistory } from '#lib/listing/pagination.js';
import { routeQueries } from '#lib/domain/routes/queries.js';
import { json, problem, routes, serve, validationProblem } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import type { UpdateApiKeyInput } from './api';
import ApiKeyEditorPage from './ApiKeyEditorPage.svelte';
import ApiKeysPage from './ApiKeysPage.svelte';
import RoutingPolicyEditor from '#lib/features/routes/routing/RoutingPolicyEditor.svelte';
import { apiKey, runtimeGeneration } from './test/fixtures';

type BeforeNavigate = Parameters<Parameters<typeof beforeNavigate>[0]>[0];

const navigation = vi.hoisted(() => ({
  guards: [] as ((event: BeforeNavigate) => void)[],
  navigated: [] as string[],
  currentPath: '/keys/key-1'
}));

vi.mock('$app/navigation', () => ({
  beforeNavigate: (guard: (event: BeforeNavigate) => void) => {
    navigation.guards.push(guard);
  },
  goto: vi.fn(async (destination: string) => {
    let cancelled = false;
    const event = {
      type: 'goto',
      shallow: false,
      from: { url: new URL(navigation.currentPath, 'http://console.test') },
      to: { url: new URL(destination, 'http://console.test') },
      cancel: () => {
        cancelled = true;
      }
    } as unknown as BeforeNavigate;
    for (const guard of navigation.guards) guard(event);
    if (!cancelled) navigation.navigated.push(destination);
  })
}));

vi.mock('$app/paths', () => ({ resolve: (path: string) => (path.startsWith('/') ? path : `/${path}`) }));

const expiryA = '2099-01-01T12:00';
const expiryB = '2099-02-01T12:00';
const originalExpiry = new Date(expiryA).toISOString();
const capabilities = { local_login_enabled: true, oidc_login_enabled: false, limits_enforced: true };
const baseKey = apiKey({
  id: 'key-1',
  lookup_id: 'lookup-1',
  name: 'browser-key',
  etag: 'etag-1',
  expires_at: originalExpiry
});

it('uses a permitted active embedding route and offers a matching connection test', async () => {
  const requests = vi.fn();
  const key = {
    ...baseKey,
    project_id: 'project',
    allowed_routes: ['old', 'other-project'],
    allowed_route_groups: ['vectors']
  };
  const route = (slug: string, project_id: string, state = 'active') => ({
    slug,
    project_id,
    state,
    latest_revision: { operations: ['generation', 'embeddings'] }
  });
  serve(
    routes({
      '/api/v1/auth/capabilities': capabilities,
      'GET /api/v1/api-keys': { items: [key] },
      'POST /api/v1/api-keys/key-1/rotate': {
        id: key.id,
        secret: 'replacement-key',
        runtime_generation: runtimeGeneration
      },
      'GET /api/v1/routes': {
        items: [
          route('old', 'project', 'retired'),
          route('other-project', 'other-project'),
          route('outside-group', 'project'),
          route('vectors-live', 'project')
        ]
      },
      'GET /api/v1/projects/project/route-groups': {
        groups: { unrelated: ['outside-group'], vectors: ['old', 'vectors-live'] }
      },
      'GET /api/v1/catalog': {
        items: ['old', 'other-project', 'outside-group', 'vectors-live'].map((id) => ({
          id,
          samples: ['openai', 'gemini'].map((sdk) => ({ sdk, operation: 'embeddings' }))
        }))
      },
      'POST /v1/embeddings': async (request) => {
        requests(new URL(request.url).pathname, await request.json(), request.headers.get('Authorization'));
        return {};
      }
    }),
    ['read', 'keys']
  );
  const { target } = mountWithState(ApiKeysPage, { listState: emptyCursorHistory() }, { attach: true });
  await eventually(() => expect(findButton(target, 'Rotate')?.disabled).toBe(false));
  clickButton(target, 'Rotate');
  clickButton(target, 'Rotate key');
  await eventually(() => expect(target.textContent).toContain('client.embeddings.create'));
  expect(target.textContent).toContain('model="vectors-live"');
  clickButton(target, 'Run connection test');
  await eventually(() =>
    expect(requests).toHaveBeenCalledExactlyOnceWith(
      '/v1/embeddings',
      { model: 'vectors-live', input: 'Connection test' },
      'Bearer replacement-key'
    )
  );
  expect(target.textContent).not.toContain('Gemini TS');
});

const chatRoute = {
  slug: 'strict-chat',
  project_id: null,
  state: 'active',
  latest_revision: { operations: ['generation'], fidelity: { mode: 'strict' } }
};
const chatCatalog = {
  items: [
    {
      id: chatRoute.slug,
      samples: [
        {
          sdk: 'openai',
          operation: 'generation',
          code: 'response = client.chat.completions.create(model="strict-chat", messages=[])\n'
        }
      ]
    }
  ]
};

it('shows the certified OpenAI Chat Completions example and probes that endpoint', async () => {
  const probe = vi.fn();
  serve(
    routes({
      '/api/v1/auth/capabilities': capabilities,
      'POST /api/v1/api-keys': { id: baseKey.id, secret: 'created-key', runtime_generation: runtimeGeneration },
      'GET /api/v1/catalog': chatCatalog,
      'GET /api/v1/routes': { items: [chatRoute] },
      'POST /v1/chat/completions': async (request) => {
        probe(new URL(request.url).pathname, await request.json());
        return {};
      }
    }),
    ['read', 'keys']
  );
  const { target } = mountWithState(ApiKeyEditorPage, { RoutingPolicyEditor }, { attach: true });
  await eventually(() => expect(findButton(target, 'Create and show key')?.disabled).toBe(false));
  setFieldValue(findControl(target, 'Key name'), 'New client');
  clickButton(target, 'Create and show key');
  await eventually(() => expect(target.textContent).toContain('client.chat.completions.create'));
  expect(target.querySelector('input[name="api-key-sdk"]')).toBeNull();
  clickButton(target, 'Run connection test');
  await eventually(() =>
    expect(probe).toHaveBeenCalledExactlyOnceWith('/v1/chat/completions', {
      model: 'strict-chat',
      messages: [{ role: 'user', content: 'Connection test' }]
    })
  );
});

it.each([
  {
    policy: { scopes: ['models_read'] },
    why: 'without inference scope',
    message: 'This key needs the inference scope'
  },
  { policy: { paused_at: baseKey.created_at }, why: 'while paused', message: 'Resume this key' }
])('shows a rotated secret $why without using the cached SDK example', async ({ policy, message }) => {
  serve(
    routes({
      '/api/v1/auth/capabilities': capabilities,
      'GET /api/v1/api-keys': { items: [{ ...baseKey, ...policy }] },
      'POST /api/v1/api-keys/key-1/rotate': {
        id: baseKey.id,
        secret: 'replacement-key',
        runtime_generation: runtimeGeneration
      },
      'GET /api/v1/catalog': chatCatalog,
      'GET /api/v1/routes': { items: [chatRoute] }
    }),
    ['read', 'keys']
  );
  const { target, client } = mountWithState(ApiKeysPage, { listState: emptyCursorHistory() }, { attach: true });
  await Promise.all([client.fetchQuery(routeQueries.all()), client.fetchQuery(routeQueries.catalog())]);
  await eventually(() => expect(findButton(target, 'Rotate')?.disabled).toBe(false));
  clickButton(target, 'Rotate');
  clickButton(target, 'Rotate key');
  await eventually(() => expect(target.textContent).toContain(message));
  expect(target.textContent).toContain('replacement-key');
  expect(findButton(target, 'Run connection test')).toBeUndefined();
});

it('still shows the newly issued secret when no permitted SDK example exists', async () => {
  const writes = vi.fn();
  serve(
    routes({
      '/api/v1/auth/capabilities': capabilities,
      'POST /api/v1/api-keys': async (request) => {
        writes(await request.json());
        return { id: baseKey.id, secret: 'created-key', runtime_generation: runtimeGeneration };
      },
      'GET /api/v1/routes': {
        items: [
          { slug: 'retired-route', project_id: null, state: 'retired', latest_revision: { operations: ['generation'] } }
        ]
      }
    }),
    ['read', 'keys']
  );
  const { target } = mountWithState(ApiKeyEditorPage, { RoutingPolicyEditor }, { attach: true });
  await eventually(() => expect(findButton(target, 'Create and show key')?.disabled).toBe(false));
  setFieldValue(findControl(target, 'Key name'), 'New client');
  clickButton(target, 'Create and show key');
  await eventually(() => expect(target.textContent).toContain('No compatible route is available'));
  expect(writes).toHaveBeenCalledExactlyOnceWith(
    expect.objectContaining({ name: 'New client', scopes: ['inference'] })
  );
  expect(target.textContent).toContain('created-key');
  expect(findButton(target, 'Run connection test')).toBeUndefined();
});

afterEach(() => {
  navigation.guards.length = 0;
  navigation.navigated.length = 0;
  navigation.currentPath = `/keys/${baseKey.id}`;
});

function renderEditor(
  handlers: {
    onPatch?: (request: Request, body: UpdateApiKeyInput) => Response | Promise<Response>;
    onGetKey?: (request: Request) => Response | Promise<Response>;
  } = {}
) {
  let currentKey = baseKey;
  const patches = vi.fn<(request: Request, body: UpdateApiKeyInput) => void>();
  serve(
    routes({
      '/api/v1/auth/capabilities': capabilities,
      [`PATCH /api/v1/api-keys/${baseKey.id}`]: async (request) => {
        const body = (await request.json()) as UpdateApiKeyInput;
        patches(request, body);
        if (handlers.onPatch) return handlers.onPatch(request, body);
        const nextEtag = `etag-${patches.mock.calls.length + 1}`;
        currentKey = {
          ...currentKey,
          name: body.name ?? currentKey.name,
          expires_at: body.expires_at !== undefined ? (body.expires_at ?? undefined) : currentKey.expires_at,
          etag: nextEtag
        };
        return { etag: nextEtag, runtime_generation: runtimeGeneration };
      },
      [`GET /api/v1/api-keys/${baseKey.id}`]: (request) =>
        handlers.onGetKey ? handlers.onGetKey(request) : currentKey,
      [`GET /api/v1/routing-policies/api-key/${baseKey.id}`]: () => ({ etag: currentKey.etag, policy: {} }),
      [`PUT /api/v1/routing-policies/api-key/${baseKey.id}`]: async (request) => {
        currentKey = { ...currentKey, etag: 'policy-etag' };
        return { etag: currentKey.etag, policy: await request.json() };
      }
    }),
    ['read', 'keys']
  );

  const confirm = vi.fn(() => false);
  vi.stubGlobal('confirm', confirm);
  const { target } = mountWithState(ApiKeyEditorPage, { keyId: baseKey.id, RoutingPolicyEditor }, { attach: true });
  const nameInput = () => findControl(target, 'Key name');
  const expiryInput = () => findControl(target, 'Expires at (optional)');
  const saveButton = () => findButton(target, 'Save and publish');
  const submit = () => submitForm(target);
  return { target, patches, confirm, nameInput, expiryInput, saveButton, submit };
}

describe('ApiKeyEditorPage editing lifecycle', () => {
  it('reveals advanced validation errors alongside errors in the basics', async () => {
    const editor = renderEditor();
    await eventually(() => expect(editor.saveButton()).toBeDefined());
    const concurrent = findControl(editor.target, 'Concurrent requests');
    const advanced = concurrent.closest('details')!;
    expect(advanced.open).toBe(false);
    advanced.open = true;
    setFieldValue(concurrent, '0');
    setFieldValue(editor.nameInput(), '');
    advanced.open = false;
    editor.submit();
    await eventually(() => expect(advanced.open).toBe(true));
    expect(concurrent.getAttribute('aria-invalid')).toBe('true');
    advanced.open = false;
    editor.submit();
    await eventually(() => expect(advanced.open).toBe(true));
    expect(editor.patches).not.toHaveBeenCalled();
  });

  it('reveals an advanced field rejected by the server', async () => {
    const editor = renderEditor({ onPatch: () => validationProblem({ allowed_agents: 'Unknown agent' }) });
    await eventually(() => expect(editor.saveButton()).toBeDefined());
    editor.submit();
    const agents = findControl(editor.target, 'Allowed published agent UUIDs');
    await eventually(() => expect(agents.closest('details')?.open).toBe(true));
    expect(agents.getAttribute('aria-invalid')).toBe('true');
    expect(editor.target.textContent).toContain('Unknown agent');
  });

  it('keeps the key draft and uses the new etag after saving a routing override', async () => {
    const editor = renderEditor();
    await eventually(() => expect(editor.saveButton()).toBeDefined());
    setFieldValue(editor.nameInput(), 'Updated name');
    const override = [...editor.target.querySelectorAll('summary')].find(
      (summary) => summary.textContent === 'Routing policy override'
    )!;
    override.click();
    await eventually(() => expect(findButton(editor.target, 'Save routing policy')?.disabled).toBe(false));
    expect(editor.saveButton()?.disabled).toBe(false);
    setFieldValue(findControl(editor.target, 'Policy configuration', HTMLTextAreaElement), '{"defaults":{}}');
    expect(editor.saveButton()?.disabled).toBe(true);
    override.click();
    expect(editor.saveButton()?.disabled).toBe(true);
    override.click();
    clickButton(editor.target, 'Save routing policy');
    await eventually(() => expect(editor.saveButton()?.disabled).toBe(false));
    editor.submit();
    await eventually(() => expect(editor.patches).toHaveBeenCalledOnce());
    const [request, body] = editor.patches.mock.calls[0];
    expect(request.headers.get('If-Match')).toBe('"policy-etag"');
    expect(body.name).toBe('Updated name');
  });

  it('shows inherited spend limits on the current budget', async () => {
    const editor = renderEditor({
      onGetKey: () =>
        json({
          ...baseKey,
          budget: {
            ...baseKey.budget,
            daily: { ...baseKey.budget.daily, effective_limit: '25' },
            weekly: { ...baseKey.budget.daily, effective_limit: '75' },
            monthly: { ...baseKey.budget.monthly, effective_limit: '150' }
          }
        })
    });
    await eventually(() => {
      const limits = editor.target.querySelector('[aria-label="Current spend budget"]');
      expect(limits?.textContent).toContain('25.00');
      expect(limits?.textContent).toContain('75.00');
      expect(limits?.textContent).toContain('150.00');
    });
  });
  it('navigates cleanly to /keys after a save without prompting for unsaved changes', async () => {
    const editor = renderEditor();
    await eventually(() => expect(editor.saveButton()).toBeDefined());
    setFieldValue(editor.nameInput(), 'browser-key-saved');

    editor.submit();

    await eventually(() => expect(navigation.navigated).toEqual(['/keys']));
    expect(editor.patches).toHaveBeenCalledOnce();
    expect(editor.confirm).not.toHaveBeenCalled();
  });

  it('keeps concurrent edits made during an in-flight save and submits them with the updated etag and expiry', async () => {
    const firstPatchStarted = Promise.withResolvers<void>();
    const releaseFirstPatch = Promise.withResolvers<void>();
    let currentKey = baseKey;
    let patchCount = 0;

    onTestFinished(() => releaseFirstPatch.resolve());

    const editor = renderEditor({
      onGetKey: () => json(currentKey),
      onPatch: async (_request, body) => {
        patchCount += 1;
        const etag = `etag-${patchCount + 1}`;
        if (patchCount === 1) {
          firstPatchStarted.resolve();
          await releaseFirstPatch.promise;
        }
        currentKey = {
          ...currentKey,
          name: body.name ?? currentKey.name,
          expires_at: body.expires_at !== undefined ? (body.expires_at ?? undefined) : currentKey.expires_at,
          etag
        };
        return json({ etag, runtime_generation: runtimeGeneration });
      }
    });

    await eventually(() => expect(editor.saveButton()).toBeDefined());
    setFieldValue(editor.nameInput(), 'browser-key-submitted');
    setFieldValue(editor.expiryInput(), expiryB);
    editor.submit();

    await firstPatchStarted.promise;
    setFieldValue(editor.nameInput(), 'browser-key-newer-edit');
    setFieldValue(editor.expiryInput(), expiryA);
    releaseFirstPatch.resolve();

    await eventually(() => expect(editor.saveButton()?.disabled).toBe(false));
    expect(editor.nameInput().value).toBe('browser-key-newer-edit');
    expect(editor.expiryInput().value).toBe(expiryA);
    expect(navigation.navigated).toEqual([]);

    clickButton(editor.target, 'Cancel');
    expect(editor.confirm).toHaveBeenCalledTimes(1);
    expect(editor.confirm).toHaveBeenCalledWith('Discard unsaved changes?');
    expect(navigation.navigated).toEqual([]);

    editor.submit();
    await eventually(() => expect(navigation.navigated).toEqual(['/keys']));
    expect(editor.patches).toHaveBeenCalledTimes(2);
    const [secondRequest, secondBody] = editor.patches.mock.calls[1];
    expect(secondRequest.headers.get('If-Match')).toBe('"etag-2"');
    expect(secondBody.name).toBe('browser-key-newer-edit');
    expect(secondBody.expires_at).toBe(originalExpiry);
    expect(editor.confirm).toHaveBeenCalledTimes(1);
  });

  it('shows a refresh alert when post-save refresh fails and allows clean cancel without confirmation', async () => {
    let saved = false;
    const editor = renderEditor({
      onGetKey: () => (saved ? problem(503, 'Try again') : json(baseKey)),
      onPatch: () => {
        saved = true;
        return json({ etag: 'etag-2', runtime_generation: runtimeGeneration });
      }
    });

    await eventually(() => expect(editor.saveButton()).toBeDefined());
    setFieldValue(editor.nameInput(), 'browser-key-refresh-failed');
    editor.submit();

    await eventually(() =>
      expect(editor.target.querySelector('[role="alert"]')?.textContent).toContain(
        'API key saved, but refreshing failed.'
      )
    );
    expect(navigation.navigated).toEqual([]);

    clickButton(editor.target, 'Cancel');
    await eventually(() => expect(navigation.navigated).toEqual(['/keys']));
    expect(editor.confirm).not.toHaveBeenCalled();
  });

  it('saves the scopes, access rules and limits entered in the key form', async () => {
    const editor = renderEditor();
    await eventually(() => expect(editor.saveButton()).toBeDefined());

    findControl(editor.target, 'Model listing').click();
    findControl(editor.target, 'Allow provider-retained state').click();
    flushSync();
    for (const [label, value] of [
      ['Requests per minute', '120'],
      ['Daily cost budget (optional)', '25']
    ] as const)
      setFieldValue(findControl(editor.target, label), value);
    editor.submit();

    await eventually(() => expect(editor.patches).toHaveBeenCalledOnce());
    expect(editor.patches.mock.calls[0][1]).toMatchObject({
      scopes: ['inference', 'models_read'],
      allow_provider_state: true,
      requests_per_minute: 120,
      daily_cost_limit: '25'
    });
  });

  it('keeps the form dirty when saving fails so cancel prompts and stays on the page when dismissed', async () => {
    const editor = renderEditor({ onPatch: () => problem(503, 'Try again') });

    await eventually(() => expect(editor.saveButton()).toBeDefined());
    setFieldValue(editor.nameInput(), 'browser-key-unsaved');
    editor.submit();

    await eventually(() => expect(editor.target.querySelector('[role="alert"]')?.textContent).toContain('Try again'));
    expect(navigation.navigated).toEqual([]);

    clickButton(editor.target, 'Cancel');
    expect(editor.confirm).toHaveBeenCalledTimes(1);
    expect(editor.confirm).toHaveBeenCalledWith('Discard unsaved changes?');
    expect(navigation.navigated).toEqual([]);
  });
});

it('opens one key without reading the key list', async () => {
  const requested: string[] = [];
  serve(
    (request) => {
      const { pathname } = new URL(request.url);
      requested.push(pathname);
      if (pathname === '/api/v1/auth/capabilities') return json(capabilities);
      if (pathname === `/api/v1/api-keys/${baseKey.id}`) return json(baseKey);
      return json({ items: [] });
    },
    ['read', 'keys']
  );
  const { target } = mountWithState(ApiKeyEditorPage, { keyId: baseKey.id, RoutingPolicyEditor }, { attach: true });
  await eventually(() => expect(findButton(target, 'Save and publish')).toBeDefined());
  expect(requested).not.toContain('/api/v1/api-keys');
  expect(requested).not.toContain(`/api/v1/routing-policies/api-key/${baseKey.id}`);
});

describe('ApiKeysPage inventory', () => {
  it.each([
    ['No overlap (immediate)', 0],
    ['1 hour', 3600],
    ['24 hours', 86400],
    ['Custom', 90]
  ] as const)('rotates with %s overlap', async (label, seconds) => {
    const rotations = vi.fn();
    serve(
      routes({
        'GET /api/v1/api-keys': { items: [baseKey] },
        'POST /api/v1/api-keys/key-1/rotate': async (request) => {
          rotations(await request.json());
          return problem(503, 'Try again');
        }
      }),
      ['read', 'keys']
    );
    const { target } = mountWithState(ApiKeysPage, { listState: emptyCursorHistory() }, { attach: true });
    await eventually(() => expect(findButton(target, 'Rotate')?.disabled).toBe(false));
    clickButton(target, 'Rotate');
    const preset = findControl(target, 'Previous secret overlap', HTMLSelectElement);
    expect(preset.selectedOptions[0].textContent).toBe('No overlap (immediate)');
    setFieldValue(preset, [...preset.options].find((option) => option.textContent === label)!.value);
    if (label === 'Custom') {
      const custom = findControl(target, 'Previous-secret overlap (seconds)');
      setFieldValue(custom, '86401');
      clickButton(target, 'Rotate key');
      expect(custom.getAttribute('aria-invalid')).toBe('true');
      setFieldValue(custom, String(seconds));
    }
    clickButton(target, 'Rotate key');
    await eventually(() => expect(rotations).toHaveBeenCalledExactlyOnceWith({ overlap_seconds: seconds }));
  });

  it('keeps the current keys and holds Next while the next page loads', async () => {
    const nextPage = Promise.withResolvers<Response>();
    onTestFinished(() => nextPage.resolve(json({ items: [] })));
    serve(
      routes({
        'GET /api/v1/api-keys': (request) =>
          new URL(request.url).searchParams.has('cursor')
            ? nextPage.promise
            : { items: [baseKey], next_cursor: 'page-two' }
      }),
      ['read', 'keys']
    );
    const listState = $state(emptyCursorHistory());
    const { target } = mountWithState(ApiKeysPage, { listState });
    await eventually(() => expect(findButton(target, 'Next')?.disabled).toBe(false));

    clickButton(target, 'Next');

    await eventually(() => expect(findButton(target, 'Next')?.disabled).toBe(true));
    expect(target.textContent).toContain(baseKey.name);
  });
});
