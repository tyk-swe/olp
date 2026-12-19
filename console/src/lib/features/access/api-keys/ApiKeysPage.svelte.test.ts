import type { beforeNavigate } from '$app/navigation';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { emptyCursorHistory } from '#lib/listing/pagination.js';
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
});
