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
    const agents = findControl(editor.target, 'Allowed published agents');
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

  it('edits an API key with soft cap enforcement and syncs threshold alerts', async () => {
    const patches = vi.fn<(body: UpdateApiKeyInput) => void>();
    const ruleCreates = vi.fn();
    const ruleUpdates = vi.fn();
    const ruleDeletes = vi.fn();
    const destinations = [
      { id: 'dest-1', name: 'Ops Slack', type: 'slack', project_id: null, etag: 'd1' },
      { id: 'dest-2', name: 'Finance Email', type: 'email', project_id: null, etag: 'd2' }
    ];
    const rules = [
      {
        id: 'rule-existing',
        name: 'browser-key monthly 80% alert',
        event: 'budget.threshold',
        project_id: null,
        subject_kind: 'api_key',
        subject_id: baseKey.id,
        window_kind: 'month',
        threshold_percent: 80,
        destination_id: 'dest-1',
        destination_name: 'Ops Slack',
        enabled: true,
        etag: 'r1'
      },
      {
        id: 'rule-remove',
        name: 'browser-key daily 90% alert',
        event: 'budget.threshold',
        project_id: null,
        subject_kind: 'api_key',
        subject_id: baseKey.id,
        window_kind: 'day',
        threshold_percent: 90,
        destination_id: 'dest-1',
        destination_name: 'Ops Slack',
        enabled: true,
        etag: 'r2'
      }
    ];

    serve(
      routes({
        '/api/v1/auth/capabilities': capabilities,
        [`GET /api/v1/api-keys/${baseKey.id}`]: () => ({
          ...baseKey,
          model_limits: { 'chat-model': { total_cost_limit: '50', budget_duration: '30d' } }
        }),
        [`PATCH /api/v1/api-keys/${baseKey.id}`]: async (request) => {
          const body = (await request.json()) as UpdateApiKeyInput;
          patches(body);
          return { etag: 'etag-2', runtime_generation: runtimeGeneration };
        },
        'GET /api/v1/notifications/rules': { items: rules },
        'GET /api/v1/notifications/destinations': { items: destinations },
        'POST /api/v1/notifications/rules': async (request) => {
          const body = await request.json();
          ruleCreates(body);
          return { ...rules[0], id: 'rule-new', ...body, etag: 'r-new' };
        },
        'PATCH /api/v1/notifications/rules/rule-existing': async (request) => {
          const body = await request.json();
          ruleUpdates(body);
          return { ...rules[0], ...body, etag: 'r1-next' };
        },
        'DELETE /api/v1/notifications/rules/rule-remove': () => {
          ruleDeletes('rule-remove');
          return undefined;
        }
      }),
      ['read', 'keys', 'configure', 'settings']
    );

    const { target } = mountWithState(ApiKeyEditorPage, { keyId: baseKey.id, RoutingPolicyEditor }, { attach: true });
    await eventually(() => expect(target.querySelectorAll('[data-alert-row]')).toHaveLength(2));

    const modeSelect = findControl(target, 'Enforcement mode', HTMLSelectElement);
    setFieldValue(modeSelect, 'soft', 'change');
    await eventually(() => expect(target.textContent).toContain('Soft cap'));

    // Update first alert threshold to 75, remove second alert, add a third alert
    const firstThreshold = target.querySelector<HTMLInputElement>('[data-alert-row="0"] input')!;
    setFieldValue(firstThreshold, '75');
    target.querySelector<HTMLButtonElement>('button[aria-label="Remove alert 2"]')!.click();
    await eventually(() => expect(target.querySelectorAll('[data-alert-row]')).toHaveLength(1));

    clickButton(target, '+ Add alert');
    await eventually(() => expect(target.querySelectorAll('[data-alert-row]')).toHaveLength(2));
    const newThreshold = target.querySelector<HTMLInputElement>('[data-alert-row="1"] input')!;
    const newDest = target.querySelectorAll<HTMLSelectElement>('[data-alert-row="1"] select')[1]!;
    setFieldValue(newThreshold, '95');
    setFieldValue(newDest, 'dest-2', 'change');

    submitForm(target);
    await eventually(() => expect(navigation.navigated.at(-1)).toBe('/keys'));
    expect(patches).toHaveBeenCalledOnce();
    expect(patches.mock.calls[0][0]).toHaveProperty('enforcement_mode', 'soft');
    expect(patches.mock.calls[0][0].model_limits).toMatchObject({
      'chat-model': { total_cost_limit: '50', budget_duration: '30d' }
    });
    expect(ruleDeletes).toHaveBeenCalledExactlyOnceWith('rule-remove');
    expect(ruleUpdates).toHaveBeenCalledExactlyOnceWith({
      window_kind: 'month',
      threshold_percent: 75,
      destination_id: 'dest-1'
    });
    expect(ruleCreates).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({
        event: 'budget.threshold',
        subject_kind: 'api_key',
        subject_id: baseKey.id,
        window_kind: 'month',
        threshold_percent: 95,
        destination_id: 'dest-2'
      })
    );
  });

  it('creates an API key with soft cap and inline threshold alerts', async () => {
    const keyCreates = vi.fn();
    const ruleCreates = vi.fn();
    serve(
      routes({
        '/api/v1/auth/capabilities': capabilities,
        'GET /api/v1/routes': { items: [] },
        'GET /api/v1/notifications/destinations': {
          items: [{ id: 'dest-1', name: 'Ops Slack', type: 'slack', project_id: null, etag: 'd1' }]
        },
        'POST /api/v1/api-keys': async (request) => {
          keyCreates(await request.json());
          return {
            id: 'created-key-1',
            lookup_id: 'lookup-created',
            secret: 'olp_soft_secret',
            runtime_generation: runtimeGeneration
          };
        },
        'POST /api/v1/notifications/rules': async (request) => {
          const body = await request.json();
          ruleCreates(body);
          return { id: 'rule-1', ...body, etag: 'r1' };
        }
      }),
      ['read', 'keys', 'configure', 'settings']
    );

    navigation.currentPath = '/keys/new';
    const { target } = mountWithState(ApiKeyEditorPage, { RoutingPolicyEditor }, { attach: true });
    await eventually(() => expect(findButton(target, '+ Add alert')?.disabled).toBe(false));

    setFieldValue(findControl(target, 'Key name'), 'soft-key');
    const allowAll = findControl(target, 'All routes in scope', HTMLInputElement);
    allowAll.click();
    setFieldValue(findControl(target, 'Monthly cost budget'), '250');
    setFieldValue(findControl(target, 'Enforcement mode', HTMLSelectElement), 'soft', 'change');

    clickButton(target, '+ Add alert');
    await eventually(() => expect(target.querySelectorAll('[data-alert-row]')).toHaveLength(1));

    submitForm(target);
    await eventually(() => expect(target.textContent).toContain('olp_soft_secret'));
    expect(keyCreates).toHaveBeenCalledOnce();
    expect(keyCreates.mock.calls[0][0]).toMatchObject({
      name: 'soft-key',
      monthly_cost_limit: '250',
      enforcement_mode: 'soft'
    });
    expect(ruleCreates).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({
        event: 'budget.threshold',
        subject_kind: 'api_key',
        subject_id: 'created-key-1',
        window_kind: 'month',
        threshold_percent: 80,
        destination_id: 'dest-1'
      })
    );
  });

  it('shows read-only alerts when operator lacks notification write permission and links Notifications when no destinations exist', async () => {
    serve(
      routes({
        '/api/v1/auth/capabilities': capabilities,
        [`GET /api/v1/api-keys/${baseKey.id}`]: () => baseKey,
        'GET /api/v1/notifications/rules': {
          items: [
            {
              id: 'rule-ro',
              name: 'Read-only alert',
              event: 'budget.threshold',
              project_id: null,
              subject_kind: 'api_key',
              subject_id: baseKey.id,
              window_kind: 'month',
              threshold_percent: 80,
              destination_id: 'dest-1',
              destination_name: 'Ops Slack',
              enabled: true,
              etag: 'r1'
            }
          ]
        },
        'GET /api/v1/notifications/destinations': {
          items: [{ id: 'dest-1', name: 'Ops Slack', type: 'slack', project_id: null, etag: 'd1' }]
        }
      }),
      ['read', 'keys']
    );

    const { target } = mountWithState(ApiKeyEditorPage, { keyId: baseKey.id, RoutingPolicyEditor }, { attach: true });
    await eventually(() => expect(target.textContent).toContain('Read-only'));
    expect(findButton(target, '+ Add alert')).toBeUndefined();
    expect(target.textContent).toContain('80%');
    expect(target.textContent).toContain('Ops Slack');
  });

  it('surfaces a non-destructive error if API key update succeeds but threshold alert sync fails', async () => {
    serve(
      routes({
        '/api/v1/auth/capabilities': capabilities,
        [`GET /api/v1/api-keys/${baseKey.id}`]: () => baseKey,
        [`PATCH /api/v1/api-keys/${baseKey.id}`]: () => ({ etag: 'etag-2', runtime_generation: runtimeGeneration }),
        'GET /api/v1/notifications/rules': { items: [] },
        'GET /api/v1/notifications/destinations': {
          items: [{ id: 'dest-1', name: 'Ops Slack', type: 'slack', project_id: null, etag: 'd1' }]
        },
        'POST /api/v1/notifications/rules': () => problem(500, 'Notification service unavailable')
      }),
      ['read', 'keys', 'configure', 'settings']
    );

    const { target } = mountWithState(ApiKeyEditorPage, { keyId: baseKey.id, RoutingPolicyEditor }, { attach: true });
    await eventually(() => expect(findButton(target, '+ Add alert')?.disabled).toBe(false));

    clickButton(target, '+ Add alert');
    await eventually(() => expect(target.querySelectorAll('[data-alert-row]')).toHaveLength(1));

    submitForm(target);
    await eventually(() =>
      expect(target.textContent).toContain('API key saved, but threshold alerts could not be updated.')
    );
    expect(navigation.navigated).toEqual([]);
  });

  it('switches route scope in one click while preserving selections, searches routes and route groups, unifies Budgets & Limits, and aligns spend reset copy', async () => {
    const patches = vi.fn<(body: UpdateApiKeyInput) => void>();
    const projectKey = apiKey({
      ...baseKey,
      project_id: 'proj-1',
      project_name: 'Core Platform Production',
      allowed_routes: ['openai/gpt-4o'],
      allowed_route_groups: ['checkout-tier-1'],
      model_limits: { 'anthropic/claude-sonnet-4-20250514': { monthly_cost_limit: '400.00' } }
    });
    serve(
      routes({
        '/api/v1/auth/capabilities': capabilities,
        [`GET /api/v1/api-keys/${projectKey.id}`]: () => projectKey,
        'GET /api/v1/routes': {
          items: [
            {
              id: 'r-1',
              slug: 'openai/gpt-4o',
              etag: 'e1',
              state: 'active',
              project_id: 'proj-1',
              revision_count: 1,
              latest_revision: {
                revision: 1,
                operations: ['generation'],
                targets: [],
                activated_at: '2026-01-01T00:00:00Z'
              }
            },
            {
              id: 'r-2',
              slug: 'anthropic/claude-sonnet-4',
              etag: 'e2',
              state: 'active',
              project_id: 'proj-1',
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
        'GET /api/v1/projects/proj-1/route-groups': {
          etag: 'rg-1',
          groups: { 'checkout-tier-1': ['openai/gpt-4o'], 'batch-jobs': ['anthropic/claude-sonnet-4'] }
        },
        [`PATCH /api/v1/api-keys/${projectKey.id}`]: async (request) => {
          patches((await request.json()) as UpdateApiKeyInput);
          return { etag: 'etag-next', runtime_generation: runtimeGeneration };
        }
      }),
      ['read', 'keys', 'configure']
    );

    const { target } = mountWithState(
      ApiKeyEditorPage,
      { keyId: projectKey.id, RoutingPolicyEditor },
      { attach: true }
    );
    await eventually(() => expect(findButton(target, 'Save and publish')).toBeDefined());

    // Verify unified Budgets & Limits section and three focused disclosures
    const headings = [...target.querySelectorAll('h2')].map((h) => h.textContent?.trim());
    expect(headings).toContain('Budgets & Limits');
    const summaries = [...target.querySelectorAll('details > summary')].map((s) => s.textContent?.trim());
    expect(summaries).toContain('Access & Identity');
    expect(summaries).toContain('Network & Rotation');
    expect(summaries).toContain('Attribution & Metadata');
    expect(summaries).not.toContain('Advanced access & limits');

    // Verify spend reset selector and confirmation modal copy
    const resetSelect = await eventually(() => {
      const el = target.querySelector<HTMLSelectElement>('select[aria-label="Reset scope"]');
      expect(el).not.toBeNull();
      return el!;
    });
    expect(resetSelect.options[0].textContent).toBe('All budget windows');
    clickButton(target, 'Reset spend');
    await eventually(() => expect(target.textContent).toContain('Historical usage records are preserved'));
    expect(target.textContent).not.toContain('Historical usage facts');
    clickButton(target, 'Cancel');

    // Verify route and route-group chips exist and switching to All routes in scope disables pickers without losing selections
    const routesInput = findControl(target, 'Routes', HTMLInputElement);
    const groupsInput = findControl(target, 'Route groups', HTMLInputElement);
    expect(routesInput.disabled).toBe(false);
    expect(groupsInput.disabled).toBe(false);
    expect(target.textContent).toContain('openai/gpt-4o');
    expect(target.textContent).toContain('checkout-tier-1');

    // Search and add a second route group via EntityPicker
    groupsInput.focus();
    await eventually(() =>
      expect([...target.querySelectorAll('[role="option"]')].some((o) => o.textContent?.includes('batch-jobs'))).toBe(
        true
      )
    );
    const batchOption = [...target.querySelectorAll<HTMLElement>('[role="option"]')].find((o) =>
      o.textContent?.includes('batch-jobs')
    )!;
    batchOption.click();
    await eventually(() => expect(target.textContent).toContain('batch-jobs'));

    // One-click switch to All routes in scope
    const allRoutesRadio = findControl(target, 'All routes in scope', HTMLInputElement);
    allRoutesRadio.click();
    await eventually(() => expect(routesInput.disabled).toBe(true));
    expect(groupsInput.disabled).toBe(true);

    // Switching back restores preserved chips
    const selectedRoutesRadio = findControl(target, 'Selected routes and groups', HTMLInputElement);
    selectedRoutesRadio.click();
    await eventually(() => expect(routesInput.disabled).toBe(false));
    expect(target.textContent).toContain('openai/gpt-4o');
    expect(target.textContent).toContain('batch-jobs');

    // Switch to All routes in scope and save -> sends allow_all_routes: true with empty arrays
    allRoutesRadio.click();
    await eventually(() => expect(routesInput.disabled).toBe(true));
    submitForm(target);
    await eventually(() => expect(patches).toHaveBeenCalledOnce());
    expect(patches.mock.calls[0][0]).toMatchObject({
      allow_all_routes: true,
      allowed_routes: [],
      allowed_route_groups: []
    });
  });

  it('surfaces limitTemplate and advanced errors alongside inline named-limit errors, clears stale row errors on edit, and commits custom route groups on blur', async () => {
    const patches = vi.fn<(body: UpdateApiKeyInput) => void>();
    const projectKey = apiKey({
      ...baseKey,
      project_id: 'proj-1',
      project_name: 'Core Platform Production',
      allowed_routes: ['openai/gpt-4o'],
      allowed_route_groups: ['checkout-tier-1'],
      route_limits: { 'openai/gpt-4o': { daily_cost_limit: '10.00' } }
    });
    serve(
      routes({
        '/api/v1/auth/capabilities': capabilities,
        [`GET /api/v1/api-keys/${projectKey.id}`]: () => projectKey,
        'GET /api/v1/routes': { items: [] },
        'GET /api/v1/projects/proj-1/route-groups': { etag: 'rg-1', groups: { 'checkout-tier-1': ['openai/gpt-4o'] } },
        'GET /api/v1/projects/proj-1/limit-templates': { etag: 'lt-1', templates: {} },
        [`PATCH /api/v1/api-keys/${projectKey.id}`]: async (request) => {
          patches((await request.json()) as UpdateApiKeyInput);
          return { etag: 'etag-next', runtime_generation: runtimeGeneration };
        }
      }),
      ['read', 'keys', 'configure']
    );

    const { target } = mountWithState(
      ApiKeyEditorPage,
      { keyId: projectKey.id, RoutingPolicyEditor },
      { attach: true }
    );
    await eventually(() => expect(findButton(target, 'Save and publish')).toBeDefined());

    // Enter invalid limit template, invalid route-limit daily budget, and uncheck all scopes
    const templateInput = findControl(target, 'Limit template', HTMLInputElement);
    setFieldValue(templateInput, 'bad template!');
    const routeRow = target.querySelector<HTMLElement>('[data-limit-row="0"]')!;
    const routeDailyInput = [...routeRow.querySelectorAll('label')].find(
      (label) => label.textContent?.trim() === 'Daily budget'
    )?.control as HTMLInputElement;
    setFieldValue(routeDailyInput, '-5');

    const inferenceScope = findControl(target, 'Inference requests', HTMLInputElement);
    inferenceScope.click();

    submitForm(target);
    await eventually(() => {
      expect(templateInput.getAttribute('aria-invalid')).toBe('true');
      expect(routeDailyInput.getAttribute('aria-invalid')).toBe('true');
      expect(target.textContent).toContain('Choose a project and a valid limit template name.');
      expect(target.textContent).toContain('Select at least one scope.');
    });

    // Editing the Daily budget input inside NamedLimitFields clears its stale inline error
    setFieldValue(routeDailyInput, '25.00');
    await eventually(() => expect(routeDailyInput.getAttribute('aria-invalid')).toBeNull());

    // Fix template and scopes, then type a custom route group and blur without pressing Enter
    setFieldValue(templateInput, '');
    inferenceScope.click();

    const groupsInput = findControl(target, 'Route groups', HTMLInputElement);
    groupsInput.focus();
    setFieldValue(groupsInput, 'custom-tier-2');
    const saveButton = findButton(target, 'Save and publish')!;
    groupsInput.dispatchEvent(new FocusEvent('focusout', { bubbles: true, relatedTarget: saveButton }));

    await eventually(() => expect(target.textContent).toContain('custom-tier-2'));
    submitForm(target);
    await eventually(() => expect(patches).toHaveBeenCalledOnce());
    expect(patches.mock.calls[0][0]).toMatchObject({
      allowed_route_groups: ['checkout-tier-1', 'custom-tier-2'],
      route_limits: { 'openai/gpt-4o': { daily_cost_limit: '25.00' } }
    });
  });

  it('does not mark the policy form dirty when changing the reset scope selector', async () => {
    const keyWithModelLimit = {
      ...baseKey,
      model_limits: { 'claude-sonnet-4-20250514': { monthly_cost_limit: '250.00' } }
    };
    const editor = renderEditor({ onGetKey: () => json(keyWithModelLimit) });

    let select: HTMLSelectElement | null = null;
    await eventually(() => {
      select = editor.target.querySelector<HTMLSelectElement>('select[aria-label="Reset scope"]');
      expect(select).not.toBeNull();
    });

    select!.value = 'claude-sonnet-4-20250514';
    select!.dispatchEvent(new Event('input', { bubbles: true }));
    select!.dispatchEvent(new Event('change', { bubbles: true }));

    // Navigating away via Cancel should proceed without triggering the unsaved-changes guard
    clickButton(editor.target, 'Cancel');
    await eventually(() => expect(navigation.navigated).toEqual(['/keys']));

    // Real policy edits still trigger the unsaved-changes guard
    navigation.navigated.length = 0;
    setFieldValue(editor.nameInput(), 'renamed-key');
    clickButton(editor.target, 'Cancel');
    await tick();
    expect(navigation.navigated).toEqual([]);
  });

  it('reports a spend-reset error instead of an API key save error when post-reset refresh fails', async () => {
    let getCount = 0;
    const keyWithModelLimit = {
      ...baseKey,
      model_limits: { 'claude-sonnet-4-20250514': { monthly_cost_limit: '250.00' } }
    };
    serve(
      routes({
        '/api/v1/auth/capabilities': capabilities,
        [`GET /api/v1/api-keys/${baseKey.id}`]: () => {
          getCount++;
          return getCount === 1 ? json(keyWithModelLimit) : problem(503, 'Database unavailable');
        },
        [`POST /api/v1/api-keys/${baseKey.id}/reset-spend`]: () => ({
          etag: 'etag-reset-1',
          spend_reset_at: '2026-01-02T00:00:00Z'
        })
      }),
      ['read', 'keys']
    );

    const { target } = mountWithState(ApiKeyEditorPage, { keyId: baseKey.id, RoutingPolicyEditor }, { attach: true });
    await eventually(() => expect(findButton(target, 'Reset spend')).toBeDefined());

    clickButton(target, 'Reset spend');
    await eventually(() => expect(target.querySelector('dialog')).not.toBeNull());

    const confirmButton = findButton(target.querySelector('dialog')!, 'Reset spend');
    expect(confirmButton).toBeDefined();
    confirmButton!.click();

    await eventually(() => {
      const alert = target.querySelector('[role="alert"]');
      expect(alert?.textContent).toContain('Spend reset, but refreshing failed.');
      expect(alert?.textContent).not.toContain('API key saved');
    });
  });

  it('reconciles selected spend-reset model when a refetched key removes model limits', async () => {
    let getCount = 0;
    const resetBodies: unknown[] = [];
    serve(
      routes({
        '/api/v1/auth/capabilities': capabilities,
        [`GET /api/v1/api-keys/${baseKey.id}`]: () => {
          getCount++;
          if (getCount === 1) {
            return json({
              ...baseKey,
              model_limits: {
                'claude-sonnet-4-20250514': { monthly_cost_limit: '250.00' },
                'gpt-4o': { monthly_cost_limit: '100.00' }
              }
            });
          }
          if (getCount === 2) {
            return json({
              ...baseKey,
              etag: 'etag-reset-1',
              model_limits: { 'gpt-4o': { monthly_cost_limit: '100.00' } }
            });
          }
          return json({ ...baseKey, etag: 'etag-reset-2', model_limits: undefined });
        },
        [`POST /api/v1/api-keys/${baseKey.id}/reset-spend`]: async (request) => {
          resetBodies.push(await request.json());
          return { etag: `etag-reset-${resetBodies.length}`, spend_reset_at: '2026-01-02T00:00:00Z' };
        }
      }),
      ['read', 'keys']
    );

    const { target } = mountWithState(ApiKeyEditorPage, { keyId: baseKey.id, RoutingPolicyEditor }, { attach: true });
    const select = await eventually(() => {
      const el = target.querySelector<HTMLSelectElement>('select[aria-label="Reset scope"]');
      expect(el).not.toBeNull();
      return el!;
    });

    // Select claude-sonnet-4-20250514 and reset spend; refetch removes that model limit
    setFieldValue(select, 'claude-sonnet-4-20250514', 'change');
    clickButton(target, 'Reset spend');
    await eventually(() => expect(target.querySelector('dialog')).not.toBeNull());
    findButton(target.querySelector('dialog')!, 'Reset spend')!.click();

    await eventually(() => {
      expect(resetBodies).toEqual([{ model: 'claude-sonnet-4-20250514' }]);
      expect(getCount).toBe(2);
      expect(select.value).toBe('');
      expect([...select.options].map((o) => o.value)).toEqual(['', 'gpt-4o']);
    });

    // Select remaining gpt-4o and reset spend; next refetch removes all model limits
    setFieldValue(select, 'gpt-4o', 'change');
    clickButton(target, 'Reset spend');
    await eventually(() => expect(target.querySelector('dialog')).not.toBeNull());
    findButton(target.querySelector('dialog')!, 'Reset spend')!.click();

    await eventually(() => {
      expect(resetBodies).toEqual([{ model: 'claude-sonnet-4-20250514' }, { model: 'gpt-4o' }]);
      expect(getCount).toBe(3);
      expect(target.querySelector('select[aria-label="Reset scope"]')).toBeNull();
    });

    // Subsequent reset targets all budget windows with an empty body
    clickButton(target, 'Reset spend');
    const dialog = await eventually(() => {
      const el = target.querySelector('dialog');
      expect(el).not.toBeNull();
      return el!;
    });
    expect(dialog.textContent).toContain('all budget windows on this key');
    expect(dialog.textContent).not.toContain('gpt-4o');
    findButton(dialog, 'Reset spend')!.click();

    await eventually(() =>
      expect(resetBodies).toEqual([{ model: 'claude-sonnet-4-20250514' }, { model: 'gpt-4o' }, {}])
    );
  });

  it('folds optional limit controls into collapsed disclosures on create and auto-opens disclosures with validation errors', async () => {
    serve(routes({ '/api/v1/auth/capabilities': capabilities, 'GET /api/v1/routes': { items: [] } }), ['read', 'keys']);

    navigation.currentPath = '/keys/new';
    const { target } = mountWithState(ApiKeyEditorPage, { RoutingPolicyEditor }, { attach: true });
    await eventually(() => expect(findButton(target, 'Create and show key')).toBeDefined());

    const limitsSection = target.querySelector('section[aria-labelledby="limits-heading"]')!;
    const expandedBudgetControls = [...limitsSection.querySelectorAll('input, select')].filter(
      (el) => !el.closest('details')
    );
    expect(expandedBudgetControls).toHaveLength(3);

    const budgetDisclosures = [...limitsSection.querySelectorAll('details')];
    expect(budgetDisclosures.map((d) => d.querySelector('summary')?.textContent?.trim())).toEqual([
      'Budget rollover',
      'Additional rate & budget limits',
      'Workflow run limits',
      'Templates, scoped limits & alerts'
    ]);
    expect(budgetDisclosures.every((d) => !d.open)).toBe(true);

    // Fill required basics, enter an invalid value inside the collapsed disclosure, and submit
    setFieldValue(findControl(target, 'Key name'), 'basic-key');
    findControl(target, 'All routes in scope', HTMLInputElement).click();
    const dailyBudget = findControl(target, 'Daily cost budget', HTMLInputElement);
    setFieldValue(dailyBudget, '-10');

    submitForm(target);
    await eventually(() => {
      expect(dailyBudget.closest('details')?.open).toBe(true);
      expect(dailyBudget.getAttribute('aria-invalid')).toBe('true');
      expect(document.activeElement).toBe(dailyBudget);
    });
  });

  it('embeds routing policy override inside the edit form and saves key and routing policy sequentially with the refreshed ETag', async () => {
    const patchHeaders: string[] = [];
    const putHeaders: string[] = [];
    const putBodies: unknown[] = [];
    let currentEtag = 'etag-1';
    const richKey = apiKey({
      ...baseKey,
      etag: currentEtag,
      tokens_per_minute: 50000,
      budget: {
        ...baseKey.budget,
        daily: { ...baseKey.budget.daily, limit: '25.00' },
        monthly: { ...baseKey.budget.monthly, limit: '100.00' }
      },
      run_limits: { max_iterations: 8 },
      route_limits: { 'openai/gpt-4o': { daily_cost_limit: '10.00' } }
    });

    serve(
      routes({
        '/api/v1/auth/capabilities': capabilities,
        [`GET /api/v1/api-keys/${richKey.id}`]: () => ({ ...richKey, etag: currentEtag }),
        [`PATCH /api/v1/api-keys/${richKey.id}`]: async (request) => {
          patchHeaders.push(request.headers.get('if-match') ?? '');
          currentEtag = 'etag-2';
          return { etag: currentEtag, runtime_generation: runtimeGeneration };
        },
        [`GET /api/v1/routing-policies/api-key/${richKey.id}`]: () => ({
          etag: currentEtag,
          policy: { allowed_strategies: ['weighted'], constraints: {}, defaults: {} }
        }),
        [`PUT /api/v1/routing-policies/api-key/${richKey.id}`]: async (request) => {
          const ifMatch = request.headers.get('if-match') ?? '';
          putHeaders.push(ifMatch);
          if (ifMatch !== `"${currentEtag}"`) return problem(412, 'ETag mismatch');
          const body = await request.json();
          putBodies.push(body);
          currentEtag = 'etag-3';
          return { etag: currentEtag, policy: body };
        }
      }),
      ['read', 'keys']
    );

    const { target } = mountWithState(ApiKeyEditorPage, { keyId: richKey.id, RoutingPolicyEditor }, { attach: true });
    await eventually(() => expect(findButton(target, 'Save and publish')).toBeDefined());

    // Configured-count badges appear on collapsed disclosures
    const summaryText = (label: string) =>
      [...target.querySelectorAll('details > summary')]
        .find((s) => s.textContent?.includes(label))
        ?.querySelector('.badge')
        ?.textContent?.trim();
    expect(summaryText('Additional rate & budget limits')).toBe('2 configured');
    expect(summaryText('Workflow run limits')).toBe('1 configured');
    expect(summaryText('Templates, scoped limits & alerts')).toBe('1 configured');

    // Routing policy override is inside the main form without nested <form> or standalone save button
    const mainForm = target.querySelector('form.key-form')!;
    const routingSummary = [...mainForm.querySelectorAll<HTMLElement>('details > summary')].find((s) =>
      s.textContent?.includes('Routing policy override')
    )!;
    expect(routingSummary).toBeDefined();
    routingSummary.click();

    const latencyCheckbox = await eventually(() => findControl(target, 'Latency', HTMLInputElement));
    expect(mainForm.querySelectorAll('form')).toHaveLength(0);
    expect(findButton(target, 'Save routing policy')).toBeUndefined();

    // Edit both a key field and a routing override; Save and publish stays enabled
    setFieldValue(findControl(target, 'Monthly cost budget', HTMLInputElement), '250.00');
    latencyCheckbox.click();

    await eventually(() => expect(summaryText('Routing policy override')).toBe('Unsaved edits'));
    const saveButton = findButton(target, 'Save and publish')!;
    expect(saveButton.disabled).toBe(false);
    expect(target.textContent).not.toContain('Save the routing policy before publishing this key.');

    submitForm(target);
    await eventually(() => expect(navigation.navigated.at(-1)).toBe('/keys'));
    expect(patchHeaders).toEqual(['"etag-1"']);
    expect(putHeaders).toEqual(['"etag-2"']);
    expect(putBodies).toEqual([{ allowed_strategies: ['weighted', 'latency'], constraints: {}, defaults: {} }]);
  });

  it('preserves routing edits, shows a partial-failure banner, and retries cleanly with the refreshed ETag when routing save fails', async () => {
    const patchHeaders: string[] = [];
    const putHeaders: string[] = [];
    let currentEtag = 'etag-1';
    let routingAttempts = 0;

    serve(
      routes({
        '/api/v1/auth/capabilities': capabilities,
        [`GET /api/v1/api-keys/${baseKey.id}`]: () => ({ ...baseKey, etag: currentEtag }),
        [`PATCH /api/v1/api-keys/${baseKey.id}`]: async (request) => {
          patchHeaders.push(request.headers.get('if-match') ?? '');
          currentEtag = `etag-${patchHeaders.length + 1}`;
          return { etag: currentEtag, runtime_generation: runtimeGeneration };
        },
        [`GET /api/v1/routing-policies/api-key/${baseKey.id}`]: () => ({
          etag: currentEtag,
          policy: { allowed_strategies: ['weighted'], constraints: {}, defaults: {} }
        }),
        [`PUT /api/v1/routing-policies/api-key/${baseKey.id}`]: async (request) => {
          routingAttempts += 1;
          const ifMatch = request.headers.get('if-match') ?? '';
          putHeaders.push(ifMatch);
          if (routingAttempts === 1) return problem(400, 'Routing strategy conflict');
          if (ifMatch !== `"${currentEtag}"`) return problem(412, 'ETag mismatch');
          const body = await request.json();
          currentEtag = 'etag-final';
          return { etag: currentEtag, policy: body };
        }
      }),
      ['read', 'keys']
    );

    const { target } = mountWithState(ApiKeyEditorPage, { keyId: baseKey.id, RoutingPolicyEditor }, { attach: true });
    await eventually(() => expect(findButton(target, 'Save and publish')).toBeDefined());

    const routingSummary = [...target.querySelectorAll<HTMLElement>('details > summary')].find((s) =>
      s.textContent?.includes('Routing policy override')
    )!;
    routingSummary.click();
    const latencyCheckbox = await eventually(() => findControl(target, 'Latency', HTMLInputElement));

    setFieldValue(findControl(target, 'Monthly cost budget', HTMLInputElement), '300.00');
    latencyCheckbox.click();
    await eventually(() => expect(latencyCheckbox.checked).toBe(true));

    submitForm(target);
    await eventually(() =>
      expect(target.textContent).toContain('API key saved, but routing policy override could not be updated.')
    );
    expect(navigation.navigated).toEqual([]);
    expect(findControl(target, 'Latency', HTMLInputElement).checked).toBe(true);
    expect(findButton(target, 'Save and publish')?.disabled).toBe(false);

    // Retry Save and publish -> uses refreshed ETag from first PATCH and succeeds
    submitForm(target);
    await eventually(() => expect(navigation.navigated.at(-1)).toBe('/keys'));
    expect(patchHeaders).toEqual(['"etag-1"', '"etag-2"']);
    expect(putHeaders).toEqual(['"etag-2"', '"etag-3"']);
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
    expect(target.textContent).toContain('Bulk changes roll out together across serving replicas.');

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

  it('lets a viewer with self_keys create a personal key within project guardrails and manage only their own personal keys', async () => {
    const ownKey = apiKey({
      id: 'key-own',
      lookup_id: 'lookup-own',
      name: 'my-personal-key',
      personal: true,
      project_id: 'proj-1',
      created_by: 'owner',
      etag: 'etag-own',
      expires_at: originalExpiry
    });
    const otherKey = apiKey({
      id: 'key-other',
      lookup_id: 'lookup-other',
      name: 'teammate-key',
      personal: true,
      project_id: 'proj-1',
      created_by: 'user-teammate',
      etag: 'etag-other',
      expires_at: originalExpiry
    });
    const regularKey = apiKey({
      id: 'key-regular',
      name: 'ordinary-key',
      project_id: 'proj-1',
      created_by: 'owner',
      personal: false
    });
    const personalCreates = vi.fn();
    const personalPauses = vi.fn();
    vi.mocked(confirmAction).mockResolvedValue(true);

    serve(
      routes({
        '/api/v1/auth/capabilities': capabilities,
        'GET /api/v1/project-memberships': { items: [{ id: 'proj-1', name: 'Checkout API', role: 'viewer' }] },
        'GET /api/v1/projects/proj-1/self-service-keys-policy': {
          policy: {
            enabled: true,
            daily_cost_limit: '10',
            monthly_cost_limit: '50',
            allowed_routes: ['chat-route'],
            max_expiry_days: 30,
            max_active_keys_per_user: 3
          },
          etag: 'ss-etag-1'
        },
        'GET /api/v1/api-keys': { items: [ownKey, otherKey, regularKey] },
        'POST /api/v1/personal-api-keys': async (request) => {
          personalCreates(await request.json());
          return {
            id: 'key-created',
            lookup_id: 'lookup-created',
            secret: 'olp_personal_secret_999',
            runtime_generation: runtimeGeneration
          };
        },
        'POST /api/v1/personal-api-keys/key-own/pause': () => {
          personalPauses('key-own');
          return { etag: 'etag-own-2', paused_at: '2026-01-01T00:00:00Z', runtime_generation: runtimeGeneration };
        },
        'GET /api/v1/api-keys/key-own/pause-rollout': {
          paused: true,
          paused_at: '2026-01-01T00:00:00Z',
          paused_authority_sequence: 2,
          enforced: true,
          replicas: []
        }
      }),
      ['read', 'self_keys']
    );

    const { target } = mountWithState(ApiKeysPage, { listState: emptyCursorHistory() }, { attach: true });
    await eventually(() => expect(target.textContent).toContain('my-personal-key'));
    expect(target.textContent).toContain('teammate-key');

    // No bulk selection or admin New API key button for viewer.
    expect(target.querySelector('input[type="checkbox"]')).toBeNull();
    expect(target.querySelector('[aria-label="Selected API keys"]')).toBeNull();
    expect(findButton(target, 'New API key')).toBeUndefined();
    expect(findButton(target, 'New personal key')).toBeDefined();

    // Row actions appear only on own personal key, not teammate's key.
    const rows = [...target.querySelectorAll('tbody tr')];
    const ownRow = rows.find((row) => row.textContent?.includes('my-personal-key'))!;
    const otherRow = rows.find((row) => row.textContent?.includes('teammate-key'))!;
    expect(findButton(ownRow, 'Pause')).toBeDefined();
    expect(findButton(ownRow, 'Rotate')).toBeDefined();
    expect(findButton(ownRow, 'Revoke')).toBeDefined();
    expect(findButton(otherRow, 'Pause')).toBeUndefined();
    expect(findButton(otherRow, 'Rotate')).toBeUndefined();
    expect(findButton(otherRow, 'Revoke')).toBeUndefined();
    const regularRow = rows.find((row) => row.textContent?.includes('ordinary-key'))!;
    expect(findButton(regularRow, 'Rotate')).toBeUndefined();
    expect(findButton(regularRow, 'Revoke')).toBeUndefined();

    // Pause own key calls personal endpoint.
    clickButton(ownRow, 'Pause');
    await eventually(() => expect(personalPauses).toHaveBeenCalledExactlyOnceWith('key-own'));

    // Open New personal key modal and verify guardrails + secret handoff.
    clickButton(target, 'New personal key');
    await eventually(() => expect(target.textContent).toContain('Daily cost cap: $10'));
    expect(target.textContent).toContain('Monthly cost cap: $50');
    expect(target.textContent).toContain('Max expiry: 30 days');
    expect(target.textContent).toContain('Contact a project manager to request elevated access.');

    setFieldValue(findControl(target, 'Key name'), 'laptop-dev');
    setFieldValue(findControl(target, 'Daily cost limit (optional)'), '5');
    setFieldValue(findControl(target, 'Expires at'), '2099-01-15T12:00');
    clickButton(target, 'Create personal key');

    await eventually(() => expect(target.textContent).toContain('olp_personal_secret_999'));
    expect(personalCreates).toHaveBeenCalledOnce();
    expect(personalCreates.mock.calls[0][0]).toMatchObject({
      name: 'laptop-dev',
      project_id: 'proj-1',
      daily_cost_limit: '5'
    });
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
    await eventually(() => expect(findControl(target, 'Routes', HTMLInputElement)).toBeDefined());
    setFieldValue(findControl(target, 'Key name'), 'onboarding-key');
    const routesInput = findControl(target, 'Routes', HTMLInputElement);
    routesInput.focus();
    await eventually(() =>
      expect([...target.querySelectorAll('[role="option"]')].some((o) => o.textContent?.includes('chat-route'))).toBe(
        true
      )
    );
    const routeOption = [...target.querySelectorAll<HTMLElement>('[role="option"]')].find((o) =>
      o.textContent?.includes('chat-route')
    )!;
    routeOption.click();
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

  it('shows a collapsible Connect with this key section on existing keys with placeholder $OLP_API_KEY and guidance for unusable keys', async () => {
    const requested: string[] = [];
    serve(
      (request) => {
        const { pathname } = new URL(request.url);
        requested.push(pathname);
        if (pathname === '/api/v1/auth/capabilities') return json(capabilities);
        if (pathname === `/api/v1/api-keys/${baseKey.id}`) return json(baseKey);
        if (pathname === '/api/v1/api-keys/paused-key') {
          return json({ ...baseKey, id: 'paused-key', paused_at: '2026-01-01T00:00:00Z' });
        }
        if (pathname === '/api/v1/api-keys/no-inference-key') {
          return json({ ...baseKey, id: 'no-inference-key', scopes: [] });
        }
        if (pathname === '/api/v1/routes') {
          return json({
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
          });
        }
        if (pathname === '/api/v1/catalog') {
          return json({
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
          });
        }
        return json({ items: [] });
      },
      ['read', 'keys']
    );

    const activeView = mountWithState(ApiKeyEditorPage, { keyId: baseKey.id, RoutingPolicyEditor }, { attach: true });
    await eventually(() => expect(findButton(activeView.target, 'Save and publish')).toBeDefined());
    expect(requested).not.toContain('/api/v1/catalog');

    const connectDetails = [...activeView.target.querySelectorAll('details')].find((el) =>
      el.querySelector('summary')?.textContent?.includes('Connect with this key')
    )!;
    expect(connectDetails).toBeDefined();
    connectDetails.open = true;
    connectDetails.dispatchEvent(new Event('toggle'));
    await eventually(() => expect(connectDetails.querySelector('pre')?.textContent).toContain('$OLP_API_KEY'));
    expect(connectDetails.querySelector('pre')?.textContent).toContain('chat-route');
    expect(connectDetails.textContent).toContain('LangChain');
    expect(connectDetails.textContent).toContain('Vercel AI SDK');
    await activeView.unmount();

    const pausedView = mountWithState(ApiKeyEditorPage, { keyId: 'paused-key', RoutingPolicyEditor }, { attach: true });
    await eventually(() => expect(pausedView.target.textContent).toContain('Connect with this key'));
    const pausedDetails = [...pausedView.target.querySelectorAll('details')].find((el) =>
      el.querySelector('summary')?.textContent?.includes('Connect with this key')
    )!;
    pausedDetails.open = true;
    pausedDetails.dispatchEvent(new Event('toggle'));
    await eventually(() =>
      expect(pausedDetails.textContent).toContain('Resume this key before sending gateway requests.')
    );
    await pausedView.unmount();

    const noScopeView = mountWithState(
      ApiKeyEditorPage,
      { keyId: 'no-inference-key', RoutingPolicyEditor },
      { attach: true }
    );
    await eventually(() => expect(noScopeView.target.textContent).toContain('Connect with this key'));
    const noScopeDetails = [...noScopeView.target.querySelectorAll('details')].find((el) =>
      el.querySelector('summary')?.textContent?.includes('Connect with this key')
    )!;
    noScopeDetails.open = true;
    noScopeDetails.dispatchEvent(new Event('toggle'));
    await eventually(() =>
      expect(noScopeDetails.textContent).toContain(
        'This key needs the inference or tools scope to send gateway requests.'
      )
    );
    await noScopeView.unmount();
  });
});
