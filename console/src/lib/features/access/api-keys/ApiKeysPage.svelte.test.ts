import type { beforeNavigate } from '$app/navigation';
import { tick } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { confirmAction } from '#lib/components/confirm.js';
import { emptyCursorHistory } from '#lib/listing/pagination.js';
import { json, problem, routes, serve, validationProblem } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { accessibleName, labelContentNameMismatches, visibleLabel } from '#test/a11y.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import type { UpdateApiKeyInput } from './api';
import ApiKeyEditorPage from './ApiKeyEditorPage.svelte';
import ApiKeysPage from './ApiKeysPage.svelte';
import RoutingPolicyEditor from '#lib/features/routes/routing/RoutingPolicyEditor.svelte';
import {
  isFirstRequestVerified,
  resetFirstRequestVerification
} from '#lib/features/overview/setupVerification.svelte.js';
import { apiKey, runtimeGeneration } from './test/fixtures';

type BeforeNavigate = Parameters<Parameters<typeof beforeNavigate>[0]>[0];

vi.mock('#lib/components/confirm.js', () => ({ confirmAction: vi.fn() }));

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
const originalExpiry = new Date(expiryA).toISOString();
const capabilities = { local_login_enabled: true, oidc_login_enabled: false, limits_enforced: true };
const baseKey = apiKey({
  id: 'key-1',
  lookup_id: 'lookup-1',
  name: 'browser-key',
  etag: 'etag-1',
  expires_at: originalExpiry
});

afterEach(() => {
  navigation.guards.length = 0;
  navigation.navigated.length = 0;
  navigation.currentPath = `/keys/${baseKey.id}`;
  resetFirstRequestVerification();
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
  it('reveals an advanced field rejected by the server', async () => {
    const editor = renderEditor({ onPatch: () => validationProblem({ allowed_agents: 'Unknown agent' }) });
    await eventually(() => expect(editor.saveButton()).toBeDefined());
    editor.submit();
    const agents = findControl(editor.target, 'Allowed published agent UUIDs');
    await eventually(() => expect(agents.closest('details')?.open).toBe(true));
    expect(agents.getAttribute('aria-invalid')).toBe('true');
    expect(editor.target.textContent).toContain('Unknown agent');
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

  it('syncs search, status, project, and reset controls to URL query params', async () => {
    const requestedUrls: string[] = [];
    serve(
      (request) => {
        const url = new URL(request.url);
        if (url.pathname === '/api/v1/auth/capabilities') return json(capabilities);
        if (url.pathname === '/api/v1/project-memberships') {
          return json({ items: [{ id: 'proj-1', name: 'Checkout API', role: 'manager' }] });
        }
        if (url.pathname === '/api/v1/users') return json({ items: [] });
        if (url.pathname === '/api/v1/api-keys') {
          requestedUrls.push(url.pathname + url.search);
          return json({ items: [baseKey] });
        }
        return json({ items: [] });
      },
      ['read', 'keys']
    );

    const { target } = mountWithState(ApiKeysPage, { listState: emptyCursorHistory() }, { attach: true });
    await eventually(() => expect(target.textContent).toContain('browser-key'));

    const statusSelect = findControl(target, 'Status', HTMLSelectElement);
    setFieldValue(statusSelect, 'active');
    await eventually(() => expect(navigation.navigated.at(-1)).toBe('/keys?status=active'));

    const projectSelect = findControl(target, 'Project', HTMLSelectElement);
    await eventually(() => expect([...projectSelect.options].some((option) => option.value === 'proj-1')).toBe(true));
    setFieldValue(projectSelect, 'proj-1');
    await eventually(() => expect(navigation.navigated.at(-1)).toBe('/keys?project_id=proj-1'));

    const searchInput = findControl(target, 'Search', HTMLInputElement);
    searchInput.value = 'prod-';
    searchInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
    await eventually(() => expect(navigation.navigated.at(-1)).toBe('/keys?q=prod-'));
  });

  it('runs bulk pause with confirmation, keeps failed rows selected, and tracks rollout', async () => {
    const key2 = apiKey({
      id: 'key-2',
      lookup_id: 'lookup-2',
      name: 'stale-key',
      etag: 'etag-2',
      expires_at: originalExpiry
    });
    const bulkCalls: { idempotencyKey: string | null; body: unknown }[] = [];
    vi.mocked(confirmAction).mockResolvedValue(true);

    serve(
      routes({
        '/api/v1/auth/capabilities': capabilities,
        'GET /api/v1/project-memberships': { items: [] },
        'GET /api/v1/users': { items: [] },
        'GET /api/v1/api-keys': { items: [baseKey, key2] },
        'GET /api/v1/api-keys/key-1/pause-rollout': {
          paused: true,
          paused_at: '2026-01-01T00:00:00Z',
          paused_authority_sequence: 2,
          enforced: true,
          replicas: [{ gateway_instance: 'gw-1', authority_sequence: 2 }]
        },
        'POST /api/v1/api-keys/bulk': async (request) => {
          bulkCalls.push({ idempotencyKey: request.headers.get('Idempotency-Key'), body: await request.json() });
          return {
            action: 'pause',
            succeeded: [{ id: baseKey.id, etag: 'etag-1-next', paused_at: '2026-01-01T00:00:00Z' }],
            failed: [
              {
                id: key2.id,
                status: 412,
                code: 'etag_mismatch',
                detail: 'This record changed. Reload it before saving.'
              }
            ],
            runtime_generation: runtimeGeneration
          };
        }
      }),
      ['read', 'keys']
    );

    const { target } = mountWithState(ApiKeysPage, { listState: emptyCursorHistory() }, { attach: true });
    await eventually(() => expect(target.textContent).toContain('stale-key'));

    const selectAll = target.querySelector<HTMLInputElement>('input[aria-label="Select all API keys on this page"]');
    expect(selectAll).not.toBeNull();
    selectAll!.click();

    await eventually(() => expect(target.textContent).toContain('2 selected'));
    expect(target.textContent).toContain('Bulk changes apply in one authority update.');

    const bulkRegion = target.querySelector<HTMLElement>('[aria-label="Selected API keys"]');
    expect(bulkRegion).not.toBeNull();
    clickButton(bulkRegion!, 'Pause');

    await eventually(() => expect(bulkCalls).toHaveLength(1));
    expect(vi.mocked(confirmAction)).toHaveBeenCalledOnce();
    expect(bulkCalls[0].idempotencyKey).toBeTruthy();
    expect(bulkCalls[0].body).toEqual({
      action: 'pause',
      items: [
        { id: baseKey.id, etag: baseKey.etag },
        { id: key2.id, etag: key2.etag }
      ]
    });

    await eventually(() => {
      expect(target.textContent).toContain('1 selected');
      expect(target.textContent).toContain('stale-key: This record changed. Reload it before saving.');
      expect(target.textContent).toContain('Pause enforced across serving replicas');
    });
  });

  it('hides row checkboxes and bulk toolbar for users without key management permission', async () => {
    serve(
      routes({
        '/api/v1/auth/capabilities': capabilities,
        'GET /api/v1/project-memberships': { items: [] },
        'GET /api/v1/users': { items: [] },
        'GET /api/v1/api-keys': { items: [baseKey] }
      }),
      ['read']
    );

    const { target } = mountWithState(ApiKeysPage, { listState: emptyCursorHistory() }, { attach: true });
    await eventually(() => expect(target.textContent).toContain('browser-key'));

    expect(findControl(target, 'Search', HTMLInputElement)).toBeDefined();
    expect(findControl(target, 'Status', HTMLSelectElement)).toBeDefined();
    expect(findControl(target, 'Project', HTMLSelectElement)).toBeDefined();
    expect(target.querySelector('input[type="checkbox"]')).toBeNull();
    expect(target.querySelector('[aria-label="Selected API keys"]')).toBeNull();
  });

  it('starts the lookup ID link accessible name with lookup_id and retains key name context', async () => {
    serve(
      routes({
        '/api/v1/auth/capabilities': capabilities,
        'GET /api/v1/project-memberships': { items: [] },
        'GET /api/v1/users': { items: [] },
        'GET /api/v1/api-keys': { items: [baseKey] }
      }),
      ['read', 'keys']
    );

    const { target } = mountWithState(ApiKeysPage, { listState: emptyCursorHistory() }, { attach: true });
    await eventually(() => expect(target.textContent).toContain(baseKey.lookup_id));

    const lookupLink = target.querySelector<HTMLAnchorElement>(`a[href*="usage?api_key_id=${baseKey.id}"]`);
    expect(lookupLink).not.toBeNull();
    expect(visibleLabel(lookupLink!)).toBe(baseKey.lookup_id);
    expect(accessibleName(lookupLink!)).toBe(`${baseKey.lookup_id}, usage for ${baseKey.name}`);
    expect(accessibleName(lookupLink!).startsWith(baseKey.lookup_id)).toBe(true);
    expect(accessibleName(lookupLink!).toLowerCase()).toContain(`usage for ${baseKey.name}`.toLowerCase());
    expect(labelContentNameMismatches(target)).toEqual([]);
  });

  it('moves focus to the select-all checkbox when clearing or completing bulk actions', async () => {
    vi.mocked(confirmAction).mockResolvedValue(true);
    serve(
      routes({
        '/api/v1/auth/capabilities': capabilities,
        'GET /api/v1/project-memberships': { items: [] },
        'GET /api/v1/users': { items: [] },
        'GET /api/v1/api-keys': { items: [baseKey] },
        'GET /api/v1/api-keys/key-1/pause-rollout': {
          paused: true,
          paused_at: '2026-01-01T00:00:00Z',
          paused_authority_sequence: 2,
          enforced: true,
          replicas: []
        },
        'POST /api/v1/api-keys/bulk': () => ({
          action: 'pause',
          succeeded: [{ id: baseKey.id, etag: 'etag-1-next', paused_at: '2026-01-01T00:00:00Z' }],
          failed: [],
          runtime_generation: runtimeGeneration
        })
      }),
      ['read', 'keys']
    );

    const { target } = mountWithState(ApiKeysPage, { listState: emptyCursorHistory() }, { attach: true });
    await eventually(() => expect(target.textContent).toContain('browser-key'));

    const selectAll = target.querySelector<HTMLInputElement>('input[aria-label="Select all API keys on this page"]')!;
    selectAll.click();
    await eventually(() => expect(target.querySelector('[aria-label="Selected API keys"]')).not.toBeNull());

    const clearButton = findButton(target.querySelector('[aria-label="Selected API keys"]')!, 'Clear')!;
    clearButton.focus();
    clearButton.click();
    await tick();

    expect(target.querySelector('[aria-label="Selected API keys"]')).toBeNull();
    expect(document.activeElement).toBe(selectAll);

    selectAll.click();
    await eventually(() => expect(target.querySelector('[aria-label="Selected API keys"]')).not.toBeNull());

    const pauseButton = findButton(target.querySelector('[aria-label="Selected API keys"]')!, 'Pause')!;
    pauseButton.focus();
    pauseButton.click();

    await eventually(() => expect(target.querySelector('[aria-label="Selected API keys"]')).toBeNull());
    await eventually(() => expect(document.activeElement).toBe(selectAll));
  });
});

describe('ApiKeyEditorPage onboarding handoffs', () => {
  function serveCreateKey({ usableApiKey = true }: { usableApiKey?: boolean } = {}) {
    serve(
      routes({
        '/api/v1/auth/capabilities': capabilities,
        'GET /api/v1/routes': {
          items: [
            {
              id: 'route-1',
              slug: 'chat-route',
              etag: 'etag-1',
              state: 'active',
              project_id: null,
              revision_count: 1,
              latest_revision: {
                revision: 1,
                operations: ['generation'],
                targets: [],
                activated_at: '2026-01-01T00:00:00Z'
              }
            }
          ]
        },
        'GET /api/v1/catalog': {
          items: [
            {
              id: 'chat-route',
              samples: [
                {
                  sdk: 'openai',
                  operation: 'generation',
                  code: 'response = client.chat.completions.create(model="chat-route", messages=[])'
                }
              ]
            }
          ]
        },
        'GET /api/v1/overview': {
          active_providers: 1,
          enabled_models: 1,
          active_routes: 1,
          usable_api_key: usableApiKey
        },
        'POST /api/v1/api-keys': () => ({
          id: 'new-key',
          lookup_id: 'lookup-new',
          secret: 'olp_test_secret_123',
          runtime_generation: runtimeGeneration
        }),
        'POST /v1/chat/completions': () => ({
          id: 'chatcmpl-1',
          choices: [{ message: { role: 'assistant', content: 'pong' } }]
        })
      }),
      ['read', 'keys', 'playground']
    );
  }

  async function createKeyWithDialog() {
    navigation.currentPath = '/keys/new';
    const { target } = mountWithState(ApiKeyEditorPage, { RoutingPolicyEditor }, { attach: true });
    await eventually(() => expect(findControl(target, 'chat-route')).toBeDefined());
    setFieldValue(findControl(target, 'Key name'), 'onboarding-key');
    const routeCheckbox = findControl(target, 'chat-route');
    if (routeCheckbox instanceof HTMLInputElement && !routeCheckbox.checked) routeCheckbox.click();
    submitForm(target);
    await eventually(() => expect(target.textContent).toContain('olp_test_secret_123'));
    return target;
  }

  it('marks step 4 complete on connection test success and lets the operator return to Overview', async () => {
    serveCreateKey();
    const target = await createKeyWithDialog();

    await eventually(() => expect(findButton(target, 'Run connection test')).toBeDefined());
    clickButton(target, 'Run connection test');
    await eventually(() => expect(target.textContent).toContain('request succeeded through route chat-route'));
    expect(isFirstRequestVerified()).toBe(true);

    clickButton(target, 'Return to Overview');
    await eventually(() => expect(navigation.navigated.at(-1)).toBe('/'));
  });

  it('offers Open Playground with the tested route and preserves /keys fallback on I have saved the key', async () => {
    serveCreateKey();
    const target = await createKeyWithDialog();
    await eventually(() => expect(findButton(target, 'Open Playground')).toBeDefined());

    clickButton(target, 'Open Playground');
    await eventually(() => expect(navigation.navigated.at(-1)).toBe('/playground?route=chat-route'));

    navigation.navigated.length = 0;
    const second = await createKeyWithDialog();
    await eventually(() => expect(findButton(second, 'I have saved the key')).toBeDefined());
    clickButton(second, 'I have saved the key');
    await eventually(() => expect(navigation.navigated.at(-1)).toBe('/keys'));
  });
});
