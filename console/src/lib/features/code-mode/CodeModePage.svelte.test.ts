import { flushSync, getAllContexts, mount, unmount } from 'svelte';
import { assert, expect, it, onTestFinished, vi } from 'vitest';
import { confirmAction } from '#lib/components/confirm.js';
import { COLLECTION_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton,
  findButton,
  mountState,
  mountWithState,
  setFieldValue
} from '#test/mount.js';
import type { CodeRoute } from './api';
import ClientConfiguration from './ClientConfiguration.svelte';
import CodeManagement from './CodeManagement.svelte';
import CodeDiagnostics from './CodeDiagnostics.svelte';
import CodeManagementDialogs from './CodeManagementDialogs.svelte';
import CodeRewritingFields from './CodeRewritingFields.svelte';
import CodeRouteList from './CodeRouteList.svelte';
import CodeSetupWizard from './CodeSetupWizard.svelte';
import { buildCodeDirectory } from './inventory';
import RouteEditor from './RouteEditor.svelte';
import SetupWizardAccountStep from './SetupWizardAccountStep.svelte';
import { runWizardProvision, validateWizardStep2 } from './setupWizard';
import { codeAccount, codePool, codeRoute } from './test/fixtures';

function controlForLabel<T extends HTMLElement>(
  root: HTMLElement,
  text: string
): T | null {
  const label = Array.from(root.querySelectorAll('label')).find(
    (item) => item.textContent?.trim() === text
  );
  if (!label?.htmlFor) return null;
  return root.querySelector<T>(`#${CSS.escape(label.htmlFor)}`);
}

vi.mock('#lib/components/confirm.js', () => ({ confirmAction: vi.fn() }));

it('shares complete project inventories across code-mode views', async () => {
  const inventoryReads = { accounts: 0, pools: 0, routes: 0 };
  const inventoryRequest = (url: URL) =>
    url.searchParams.get('project_id') === 'atlas' &&
    url.searchParams.get('limit') === String(COLLECTION_PAGE_SIZE);
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/code/routes' && !inventoryRequest(url)) {
        return json({ items: [codeRoute({ slug: 'shared-coding' })] });
      }
      if (!inventoryRequest(url)) return json({ items: [] });
      if (url.pathname === '/api/v1/code/accounts') {
        inventoryReads.accounts += 1;
        return json({
          items: [codeAccount({ name: 'Shared subscription account' })]
        });
      }
      if (url.pathname === '/api/v1/code/pools') {
        inventoryReads.pools += 1;
        return json({
          items: [codePool({ name: 'Shared subscription pool' })]
        });
      }
      if (url.pathname === '/api/v1/code/routes') {
        inventoryReads.routes += 1;
        return json({ items: [codeRoute({ slug: 'shared-coding' })] });
      }
      return json({ items: [] });
    },
    ['read', 'configure']
  );

  const { target } = mountState(
    ({ target: root }) => {
      const context = getAllContexts();
      const managementProps = {
        projectId: 'atlas',
        allowed: false,
        gatewayURL: 'https://olp.example',
        onGatewayURLChange: vi.fn(),
        onDraftChange: vi.fn()
      };
      const mounted = [
        mount(CodeManagement, {
          target: root,
          props: { ...managementProps, kind: 'routes' as const },
          context
        }),
        mount(CodeManagement, {
          target: root,
          props: { ...managementProps, kind: 'budgets' as const },
          context
        }),
        mount(CodeDiagnostics, {
          target: root,
          props: {
            projectId: 'atlas',
            kind: 'attempts' as const,
            allowed: false
          },
          context
        }),
        mount(CodeSetupWizard, {
          target: root,
          props: {
            projectId: 'atlas',
            gatewayURL: 'https://olp.example',
            onGatewayURLChange: vi.fn(),
            onClose: vi.fn()
          },
          context
        })
      ];
      onTestFinished(async () => {
        for (const child of mounted) await unmount(child);
      });
    },
    { attach: true }
  );

  await eventually(() => {
    expect(target.textContent).toContain('Shared subscription account');
    expect(target.textContent).toContain('Shared subscription pool');
    expect(target.textContent).toContain('/code/shared-coding');
  });
  expect(inventoryReads).toEqual({ accounts: 1, pools: 1, routes: 1 });
});

it('resolves pool names and exposes Connect client and Publish changes on routes', async () => {
  serve(
    (request) => {
      const { pathname } = new URL(request.url);
      if (pathname === '/api/v1/code/routes') {
        return json({
          items: [
            {
              id: 'route-1',
              project_id: 'atlas',
              slug: 'team-coding',
              pool_id: 'pool-1',
              models: ['gpt-5.4'],
              enabled: true,
              adapters: ['codex'],
              revision: 2,
              revision_id: 'rev-2',
              published_at: '2026-12-01T10:00:00Z',
              has_unpublished_changes: true,
              etag: 'etag-1'
            }
          ]
        });
      }
      if (pathname === '/api/v1/code/pools') {
        return json({
          items: [
            {
              id: 'pool-1',
              project_id: 'atlas',
              name: 'Engineering Subscriptions',
              kind: 'personal',
              account_ids: ['acc-1'],
              api_key_ids: ['key-1'],
              etag: 'etag-pool'
            }
          ]
        });
      }
      if (pathname === '/api/v1/code/accounts') {
        return json({
          items: [
            {
              id: 'acc-1',
              project_id: 'atlas',
              name: 'Primary Codex',
              adapter: 'codex',
              models: ['gpt-5.4'],
              enabled: true,
              eligible: true,
              draining: false,
              grant_state: 'active',
              health: 'healthy',
              remaining_pins: 0,
              provider_id: 'prov-1',
              credential_id: 'cred-1',
              principal: 'acct_1',
              etag: 'etag-acc'
            }
          ]
        });
      }
      return json({ items: [] });
    },
    ['read', 'configure']
  );

  const { target } = mountWithState(
    CodeManagement,
    {
      projectId: 'atlas',
      kind: 'routes',
      allowed: true,
      gatewayURL: 'https://olp.example',
      onGatewayURLChange: vi.fn(),
      onDraftChange: vi.fn(),
      onQuickSetup: vi.fn()
    },
    { attach: true }
  );

  await eventually(() => {
    expect(target.textContent).toContain('Engineering Subscriptions');
    expect(target.textContent).toContain('Unpublished changes · Rev 2');
  });
  expect(target.textContent).not.toContain('pool-1');
  expect(findButton(target, 'Connect client')).toBeDefined();
  expect(findButton(target, 'Publish changes')).toBeDefined();
});

it('keeps an unsaved pool when refreshing its account choices fails', async () => {
  let accountReadFails = false;
  serve(
    (request) => {
      const { pathname } = new URL(request.url);
      if (pathname === '/api/v1/code/accounts' && accountReadFails) {
        return json({ title: 'Accounts unavailable', status: 503 }, 503);
      }
      return json({ items: [] });
    },
    ['read', 'configure']
  );
  const { target, client } = mountWithState(
    CodeManagement,
    {
      projectId: 'atlas',
      kind: 'pools',
      allowed: true,
      gatewayURL: 'https://olp.example',
      onGatewayURLChange: vi.fn(),
      onDraftChange: vi.fn()
    },
    {
      attach: true,
      configureClient: (c) => c.setDefaultOptions({ queries: { retry: false } })
    }
  );
  await eventually(() => assert.isDefined(findButton(target, 'Create pool')));
  clickButton(target, 'Create pool');
  const name = await eventually(() => {
    const field = controlForLabel<HTMLInputElement>(target, 'Pool name');
    assert.instanceOf(field, HTMLInputElement);
    return field;
  });
  setFieldValue(name, 'On-call pool');

  accountReadFails = true;
  await client.refetchQueries();
  await eventually(() =>
    expect(findButton(target, 'Retry choices')).toBeDefined()
  );
  expect(controlForLabel<HTMLInputElement>(target, 'Pool name')?.value).toBe(
    'On-call pool'
  );

  accountReadFails = false;
  clickButton(target, 'Retry choices');
  await eventually(() =>
    expect(findButton(target, 'Retry choices')).toBeUndefined()
  );
  expect(controlForLabel<HTMLInputElement>(target, 'Pool name')?.value).toBe(
    'On-call pool'
  );
});

it('offers Quick setup in the empty routes state', async () => {
  const onQuickSetup = vi.fn();
  serve(() => json({ items: [] }), ['read', 'configure']);
  const { target } = mountWithState(
    CodeManagement,
    {
      projectId: 'atlas',
      kind: 'routes',
      allowed: true,
      gatewayURL: 'https://olp.example',
      onGatewayURLChange: vi.fn(),
      onDraftChange: vi.fn(),
      onQuickSetup
    },
    { attach: true }
  );
  await eventually(() => assert.isDefined(findButton(target, 'Quick setup')));
  clickButton(target, 'Quick setup');
  expect(onQuickSetup).toHaveBeenCalledOnce();
});

it('auto-fills pool models in RouteEditor and only shows Codex opt-ins for Codex pools', async () => {
  const glmAccount = codeAccount({
    id: 'acc-glm',
    name: 'Team GLM',
    adapter: 'zai_coding',
    models: ['glm-5.4'],
    research_eligible: false
  });
  const codexAccount = codeAccount({
    id: 'acc-codex',
    name: 'Team Codex',
    adapter: 'codex',
    models: ['gpt-5.4'],
    research_eligible: false
  });
  const glmPool = codePool({
    id: 'pool-glm',
    name: 'GLM Pool',
    kind: 'shared',
    account_ids: ['acc-glm']
  });
  const codexPool = codePool({
    id: 'pool-codex',
    name: 'Codex Pool',
    kind: 'personal',
    account_ids: ['acc-codex']
  });

  const { target } = mountWithState(
    RouteEditor,
    {
      projectId: 'atlas',
      pools: [glmPool, codexPool],
      accounts: [glmAccount, codexAccount],
      allowed: true,
      onDraftChange: vi.fn(),
      onSaved: vi.fn(async () => undefined),
      onCancel: vi.fn()
    },
    { attach: true }
  );

  const poolSelect = controlForLabel<HTMLSelectElement>(target, 'Account pool');
  assert.instanceOf(poolSelect, HTMLSelectElement);
  setFieldValue(poolSelect, 'pool-glm', 'change');

  await eventually(() => expect(target.textContent).toContain('glm-5.4'));
  expect(target.querySelector('#code-codex-cli-identity')).toBeNull();

  setFieldValue(poolSelect, 'pool-codex', 'change');
  await eventually(() =>
    expect(target.querySelector('#code-codex-cli-identity')).not.toBeNull()
  );
});

it('renders the olp code-setup CLI command with the route slug for Codex', async () => {
  serve((request) => {
    const { pathname } = new URL(request.url);
    if (pathname === '/api/v1/code/routes/route-1/client-config') {
      return json({
        route_slug: 'team-coding',
        revision_id: 'rev-1',
        revision: 1,
        base_url: 'https://olp.example/code/team-coding',
        native_models: ['gpt-5.4'],
        models: [],
        adapters: ['codex'],
        client: 'codex',
        platform: 'linux',
        file: '~/.codex/config.toml',
        instructions: 'Merge into config.toml.',
        supported_clients: ['codex'],
        client_version: '0.171.0',
        model: 'gpt-5.4',
        plan_model: null,
        small_model: null,
        format: 'toml',
        configuration: 'model = "gpt-5.4"',
        qualification_gaps: ['Fixture coverage only.']
      });
    }
    return json({ title: 'Not Found', status: 404 }, 404);
  });

  const route = codeRoute();

  const { target } = mountWithState(
    ClientConfiguration,
    { route, gatewayURL: 'https://olp.example' },
    { attach: true }
  );

  await eventually(() =>
    expect(target.textContent).toContain(
      'olp code-setup apply --route team-coding --gateway-url https://olp.example --model gpt-5.4'
    )
  );
});

it('keeps gateway address editable when client config generation fails', async () => {
  serve(() =>
    json(
      {
        title: 'Use HTTPS, or HTTP on loopback for local development.',
        status: 400
      },
      400
    )
  );
  const route = codeRoute();
  const onGatewayURLChange = vi.fn();
  const { target } = mountWithState(
    ClientConfiguration,
    { route, gatewayURL: 'http://bad.example', onGatewayURLChange },
    {
      attach: true,
      configureClient: (c) => c.setDefaultOptions({ queries: { retry: false } })
    }
  );
  const gatewayInput = await eventually(() => {
    const input = target.querySelector<HTMLInputElement>(
      '#code-gateway-url-route-1'
    );
    assert.instanceOf(input, HTMLInputElement);
    return input;
  });
  setFieldValue(gatewayInput, 'https://olp.example', 'change');
  expect(onGatewayURLChange).toHaveBeenCalledWith('https://olp.example');
});

it('retains updated ETag after save succeeds and publish fails, and keeps dirty state when confirm is declined', async () => {
  const ifMatchHeaders: string[] = [];
  let publishAttempts = 0;
  serve(
    (request) => {
      const { pathname } = new URL(request.url);
      if (
        pathname === '/api/v1/code/routes/route-1' &&
        request.method === 'PUT'
      ) {
        ifMatchHeaders.push(request.headers.get('If-Match') ?? '');
        return json({
          id: 'route-1',
          project_id: 'atlas',
          slug: 'team-coding',
          pool_id: 'pool-1',
          models: ['gpt-5.4'],
          enabled: true,
          adapters: ['codex'],
          revision: 1,
          revision_id: 'rev-1',
          published_at: '2026-12-01T00:00:00Z',
          codex_cli_identity: true,
          etag: `etag-${ifMatchHeaders.length + 1}`
        });
      }
      if (pathname === '/api/v1/code/routes/route-1/publish') {
        publishAttempts += 1;
        if (publishAttempts === 1) {
          return json({ title: 'Model unavailable in pool', status: 400 }, 400);
        }
        return json({
          id: 'route-1',
          slug: 'team-coding',
          revision: 2,
          revision_id: 'rev-2',
          published_at: '2026-12-02T00:00:00Z',
          etag: 'etag-final'
        });
      }
      return json({ items: [] });
    },
    ['read', 'configure']
  );

  const codexAccount = codeAccount();
  const pool = codePool();
  const current = codeRoute({ codex_cli_identity: true });

  const onDraftChange = vi.fn();
  const onSaved = vi.fn(async () => undefined);
  vi.mocked(confirmAction)
    .mockResolvedValueOnce(false)
    .mockResolvedValueOnce(true)
    .mockResolvedValueOnce(true);

  const { target } = mountWithState(
    RouteEditor,
    {
      current,
      projectId: 'atlas',
      pools: [pool],
      accounts: [codexAccount],
      allowed: true,
      onDraftChange,
      onSaved,
      onCancel: vi.fn()
    },
    { attach: true }
  );

  const enabledCheckbox = target.querySelector<HTMLInputElement>(
    'input[type="checkbox"]'
  );
  assert.instanceOf(enabledCheckbox, HTMLInputElement);
  enabledCheckbox.click();
  flushSync();
  expect(onDraftChange).toHaveBeenLastCalledWith(true);

  clickButton(target, 'Save & publish');
  await eventually(() => expect(confirmAction).toHaveBeenCalledTimes(1));
  expect(ifMatchHeaders).toEqual([]);
  expect(onDraftChange).toHaveBeenLastCalledWith(true);

  clickButton(target, 'Save & publish');
  await eventually(() =>
    expect(target.textContent).toContain('Model unavailable in pool')
  );
  expect(ifMatchHeaders).toEqual(['"etag-1"']);

  clickButton(target, 'Save & publish');
  await eventually(() => expect(onSaved).toHaveBeenCalledOnce());
  expect(ifMatchHeaders).toEqual(['"etag-1"', '"etag-2"']);
});

it('reconciles pool edits on wizard retry and requires Antigravity opt-in', async () => {
  const baseSubmission = {
    projectId: 'atlas',
    userId: 'user-1',
    accountMode: 'existing' as const,
    selectedAccountId: 'acc-1',
    providerId: '',
    credentialId: '',
    accountName: '',
    models: ['gemini-2.5-pro'],
    poolMode: 'new' as const,
    selectedPoolId: '',
    poolName: 'My Pool',
    poolKind: 'personal' as const,
    keyIds: ['key-1'],
    routeSlug: 'ag-coding',
    requiresAntigravityOptIn: true,
    chatToAntigravity: false
  };
  expect(validateWizardStep2(baseSubmission)).toContain('Antigravity');
  expect(
    validateWizardStep2({ ...baseSubmission, chatToAntigravity: true })
  ).toBeNull();

  const poolBodies: unknown[] = [];
  let routeCreates = 0;
  serve(async (request) => {
    const { pathname } = new URL(request.url);
    if (pathname === '/api/v1/code/pools' && request.method === 'POST') {
      const body = await request.json();
      poolBodies.push(body);
      return json({
        id: 'pool-created',
        kind: 'personal',
        owner_user_id: 'user-1',
        etag: 'pool-etag-1'
      });
    }
    if (
      pathname === '/api/v1/code/pools/pool-created' &&
      request.method === 'PUT'
    ) {
      const body = await request.json();
      poolBodies.push(body);
      return json({
        id: 'pool-created',
        kind: 'personal',
        owner_user_id: 'user-1',
        etag: 'pool-etag-2'
      });
    }
    if (pathname === '/api/v1/code/routes' && request.method === 'POST') {
      routeCreates += 1;
      if (routeCreates === 1) {
        return json({ title: 'Slug already exists', status: 409 }, 409);
      }
      const body = (await request.json()) as { chat_to_antigravity?: boolean };
      expect(body.chat_to_antigravity).toBe(true);
      return json({ id: 'route-created', slug: 'ag-coding-2', etag: 'r-1' });
    }
    if (pathname === '/api/v1/code/routes/route-created/publish') {
      return json({
        id: 'route-created',
        slug: 'ag-coding-2',
        revision: 1,
        etag: 'r-2'
      });
    }
    return json({ title: 'Not Found', status: 404 }, 404);
  });

  let progress = { account: null, pool: null, route: null };
  await expect(
    runWizardProvision(
      { ...baseSubmission, chatToAntigravity: true },
      'req-1',
      progress,
      (next) => (progress = next as typeof progress)
    )
  ).rejects.toThrow();

  await runWizardProvision(
    {
      ...baseSubmission,
      chatToAntigravity: true,
      keyIds: ['key-1', 'key-2'],
      routeSlug: 'ag-coding-2'
    },
    'req-2',
    progress,
    (next) => (progress = next as typeof progress)
  );
  expect(poolBodies).toHaveLength(2);
  expect((poolBodies[1] as { api_key_ids: string[] }).api_key_ids).toEqual([
    'key-1',
    'key-2'
  ]);
});

it('filters reusable pools by selected account and prevents dismissal while provisioning', async () => {
  const heldRoute = Promise.withResolvers<Response>();
  serve(
    (request) => {
      const { pathname } = new URL(request.url);
      if (pathname === '/api/v1/code/accounts') {
        return json({
          items: [
            {
              id: 'acc-1',
              project_id: 'atlas',
              name: 'Codex One',
              adapter: 'codex',
              models: ['gpt-5.4'],
              enabled: true
            }
          ]
        });
      }
      if (pathname === '/api/v1/code/pools') {
        return json({
          items: [
            {
              id: 'pool-matching',
              project_id: 'atlas',
              name: 'Matching Pool',
              kind: 'personal',
              account_ids: ['acc-1'],
              api_key_ids: []
            },
            {
              id: 'pool-other',
              project_id: 'atlas',
              name: 'Unrelated Pool',
              kind: 'shared',
              account_ids: ['acc-other'],
              api_key_ids: []
            }
          ]
        });
      }
      if (pathname === '/api/v1/code/routes' && request.method === 'POST') {
        return heldRoute.promise;
      }
      if (pathname === '/api/v1/code/routes/route-1/publish') {
        return json({
          id: 'route-1',
          slug: 'codex-coding',
          revision: 1,
          revision_id: 'rev-1',
          published_at: '2026-12-02T00:00:00Z',
          etag: 'r-2'
        });
      }
      if (pathname === '/api/v1/code/routes/route-1/client-config') {
        return json({
          route_slug: 'codex-coding',
          revision_id: 'rev-1',
          revision: 1,
          base_url: 'https://olp.example/code/codex-coding',
          native_models: ['gpt-5.4'],
          models: [],
          adapters: ['codex'],
          client: 'codex',
          platform: 'linux',
          file: '~/.codex/config.toml',
          instructions: 'Merge into config.toml.',
          supported_clients: ['codex'],
          client_version: '0.171.0',
          model: 'gpt-5.4',
          plan_model: null,
          small_model: null,
          format: 'toml',
          configuration: 'model = "gpt-5.4"',
          qualification_gaps: []
        });
      }
      return json({ items: [] });
    },
    ['read', 'configure']
  );

  const onClose = vi.fn();
  const { target } = mountWithState(
    CodeSetupWizard,
    {
      projectId: 'atlas',
      gatewayURL: 'https://olp.example',
      onGatewayURLChange: vi.fn(),
      onClose
    },
    { attach: true }
  );

  await eventually(() =>
    expect(findButton(target, 'Use existing account (1)')).toBeDefined()
  );
  clickButton(target, 'Use existing account (1)');
  await eventually(() => expect(target.textContent).toContain('Codex One'));
  clickButton(target, 'Continue');

  await eventually(() =>
    expect(findButton(target, 'Use existing pool')).toBeDefined()
  );
  clickButton(target, 'Use existing pool');
  await eventually(() => expect(target.textContent).toContain('Matching Pool'));
  expect(target.textContent).not.toContain('Unrelated Pool');

  clickButton(target, 'Create & publish route');
  await eventually(() =>
    expect(findButton(target, 'Publishing…')?.disabled).toBe(true)
  );

  const dialog = target.querySelector<HTMLDialogElement>('dialog');
  assert.instanceOf(dialog, HTMLDialogElement);
  const cancelEvent = new Event('cancel', { cancelable: true });
  dialog.dispatchEvent(cancelEvent);
  expect(cancelEvent.defaultPrevented).toBe(true);
  dialog.click();
  expect(onClose).not.toHaveBeenCalled();

  heldRoute.resolve(json({ id: 'route-1', slug: 'codex-coding', etag: 'r-1' }));
  await eventually(() =>
    expect(target.textContent).toContain('/code/codex-coding is ready')
  );
});

it('deduplicates duplicate alias names in recovery pool model options', () => {
  const { target } = mountWithState(
    CodeRewritingFields,
    {
      modelRewriting: true,
      aliases: [
        { id: 'a1', alias: 'team-code', target: 'gpt-5.4' },
        { id: 'a2', alias: 'team-code', target: 'gpt-5.4-mini' }
      ],
      modelPools: [
        {
          id: 'p1',
          publicModel: 'team-code',
          targets: ['gpt-5.4', 'gpt-5.4-mini']
        }
      ],
      recoveryAttempts: 1,
      models: ['gpt-5.4', 'gpt-5.4-mini']
    },
    { attach: true }
  );
  const select = target.querySelector<HTMLSelectElement>(
    'select[aria-label="Public model"]'
  );
  assert.instanceOf(select, HTMLSelectElement);
  const values = Array.from(select.options).map((option) => option.value);
  expect(values.filter((value) => value === 'team-code')).toHaveLength(1);
});

it('disables account-mode switching while enrollment is active', () => {
  const { target } = mountWithState(
    SetupWizardAccountStep,
    {
      projectId: 'atlas',
      accountMode: 'new',
      selectedAccountId: '',
      providerId: '',
      credentialId: '',
      accountName: '',
      accountModels: [],
      enrolling: true,
      eligibleAccounts: [codeAccount({ name: 'Codex One' })],
      enrolledCredentials: [],
      error: '',
      onContinue: vi.fn(),
      onCancel: vi.fn()
    },
    { attach: true }
  );
  expect(findButton(target, 'Connect new subscription')?.disabled).toBe(true);
  expect(findButton(target, 'Use existing account (1)')?.disabled).toBe(true);
});

it('resumes pending wizard publication without rewriting the route after an uncertain failure', async () => {
  const calls: string[] = [];
  const publishKeys: string[] = [];
  let publishAttempts = 0;
  serve((request) => {
    const { pathname } = new URL(request.url);
    calls.push(`${request.method} ${pathname}`);
    if (pathname === '/api/v1/code/routes' && request.method === 'POST') {
      return json({ id: 'route-1', slug: 'codex-coding', etag: 'r-1' });
    }
    if (pathname === '/api/v1/code/routes/route-1/publish') {
      publishAttempts += 1;
      publishKeys.push(request.headers.get('Idempotency-Key') ?? '');
      if (publishAttempts === 1) {
        return json({ title: 'Gateway timeout', status: 504 }, 504);
      }
      return json({
        id: 'route-1',
        slug: 'codex-coding',
        revision: 1,
        revision_id: 'rev-1',
        published_at: '2026-12-02T00:00:00Z',
        etag: 'r-2'
      });
    }
    return json({ title: 'Unexpected', status: 412 }, 412);
  });

  const submission = {
    projectId: 'atlas',
    userId: 'user-1',
    accountMode: 'existing' as const,
    selectedAccountId: 'acc-1',
    providerId: '',
    credentialId: '',
    accountName: '',
    models: ['gpt-5.4'],
    poolMode: 'existing' as const,
    selectedPoolId: 'pool-1',
    poolName: '',
    poolKind: 'personal' as const,
    keyIds: [],
    routeSlug: 'codex-coding',
    requiresAntigravityOptIn: false,
    chatToAntigravity: false
  };

  let progress: {
    account: null;
    pool: null;
    route: CodeRoute | null;
    pendingPublishRequestId?: string | null;
  } = { account: null, pool: null, route: null };

  await expect(
    runWizardProvision(submission, 'req-1', progress, (next) => {
      progress = next as typeof progress;
    })
  ).rejects.toThrow();
  expect(progress.pendingPublishRequestId).toBe('req-1-publish');

  const published = await runWizardProvision(
    submission,
    'req-2',
    progress,
    (next) => {
      progress = next as typeof progress;
    }
  );
  expect(published.revision).toBe(1);
  expect(progress.pendingPublishRequestId).toBeNull();
  expect(calls).toEqual([
    'POST /api/v1/code/routes',
    'POST /api/v1/code/routes/route-1/publish',
    'POST /api/v1/code/routes/route-1/publish'
  ]);
  expect(publishKeys).toEqual(['req-1-publish', 'req-1-publish']);
});

it('retries pending RouteEditor publication with the same idempotency key without resaving draft', async () => {
  const calls: string[] = [];
  const publishKeys: string[] = [];
  let publishAttempts = 0;
  serve(
    (request) => {
      const { pathname } = new URL(request.url);
      calls.push(`${request.method} ${pathname}`);
      if (
        pathname === '/api/v1/code/routes/route-1' &&
        request.method === 'PUT'
      ) {
        return json({
          id: 'route-1',
          project_id: 'atlas',
          slug: 'team-coding',
          pool_id: 'pool-1',
          models: ['gpt-5.4'],
          enabled: true,
          etag: 'etag-2'
        });
      }
      if (pathname === '/api/v1/code/routes/route-1/publish') {
        publishAttempts += 1;
        publishKeys.push(request.headers.get('Idempotency-Key') ?? '');
        if (publishAttempts === 1) {
          return json({ title: 'Gateway timeout', status: 504 }, 504);
        }
        return json({
          id: 'route-1',
          slug: 'team-coding',
          revision: 2,
          revision_id: 'rev-2',
          published_at: '2026-12-02T00:00:00Z',
          etag: 'etag-3'
        });
      }
      return json({ title: 'Precondition failed', status: 412 }, 412);
    },
    ['read', 'configure']
  );

  const codexAccount = codeAccount();
  const pool = codePool();
  const current = codeRoute();
  const onSaved = vi.fn(async () => undefined);

  const { target } = mountWithState(
    RouteEditor,
    {
      current,
      projectId: 'atlas',
      pools: [pool],
      accounts: [codexAccount],
      allowed: true,
      onDraftChange: vi.fn(),
      onSaved,
      onCancel: vi.fn()
    },
    { attach: true }
  );

  clickButton(target, 'Save & publish');
  await eventually(() =>
    expect(findButton(target, 'Retry publish')).toBeDefined()
  );
  expect(findButton(target, 'Save draft')).toBeUndefined();

  clickButton(target, 'Retry publish');
  await eventually(() => expect(onSaved).toHaveBeenCalledOnce());
  expect(calls).toEqual([
    'PUT /api/v1/code/routes/route-1',
    'POST /api/v1/code/routes/route-1/publish',
    'POST /api/v1/code/routes/route-1/publish'
  ]);
  expect(publishKeys).toHaveLength(2);
  expect(publishKeys[0]).not.toBe('');
  expect(publishKeys[1]).toBe(publishKeys[0]);
});

it('keeps Republish available for published routes with unchanged drafts', () => {
  const onPublish = vi.fn();
  const route = codeRoute({
    revision: 2,
    revision_id: 'rev-2',
    has_unpublished_changes: false
  });
  const { target } = mountWithState(
    CodeRouteList,
    {
      items: [route],
      directory: buildCodeDirectory({}),
      allowed: true,
      busy: false,
      onConnect: vi.fn(),
      onEdit: vi.fn(),
      onPublish,
      onRevisions: vi.fn()
    },
    { attach: true }
  );
  clickButton(target, 'Republish');
  expect(onPublish).toHaveBeenCalledWith(route);
});

it('blocks resource editor dialog dismissal while a write is in flight', async () => {
  const heldSave = Promise.withResolvers<Response>();
  serve(
    (request) => {
      const { pathname } = new URL(request.url);
      if (
        pathname === '/api/v1/code/routes/route-1' &&
        request.method === 'PUT'
      ) {
        return heldSave.promise;
      }
      if (pathname === '/api/v1/code/routes/route-1/publish') {
        return json({
          id: 'route-1',
          slug: 'team-coding',
          revision: 2,
          revision_id: 'rev-2',
          published_at: '2026-12-02T00:00:00Z',
          etag: 'etag-3'
        });
      }
      return json({ items: [] });
    },
    ['read', 'configure']
  );

  const account = codeAccount();
  const pool = codePool();
  const route = codeRoute();
  const onCloseEditor = vi.fn();
  const onSaved = vi.fn(async () => undefined);

  const { target } = mountWithState(
    CodeManagementDialogs,
    {
      editing: { kind: 'routes', current: route },
      editorTitle: 'Edit route',
      editorDirty: true,
      projectId: 'atlas',
      allowed: true,
      refsData: { accounts: [account], pools: [pool], routes: [route] },
      refsError: null,
      providers: [],
      directory: buildCodeDirectory({ accounts: [account], pools: [pool] }),
      connectRoute: null,
      revisionsRoute: null,
      inspectedAccount: null,
      gatewayURL: 'https://olp.example',
      onGatewayURLChange: vi.fn(),
      onDraftChange: vi.fn(),
      onRetryRefs: vi.fn(),
      onSaved,
      onCloseEditor,
      onCloseConnect: vi.fn(),
      onCloseRevisions: vi.fn(),
      onCloseInspect: vi.fn()
    },
    { attach: true }
  );

  clickButton(target, 'Save & publish');
  await eventually(() =>
    expect(findButton(target, 'Publishing…')?.disabled).toBe(true)
  );

  const dialog = target.querySelector<HTMLDialogElement>('dialog');
  assert.instanceOf(dialog, HTMLDialogElement);
  const cancelEvent = new Event('cancel', { cancelable: true });
  dialog.dispatchEvent(cancelEvent);
  expect(cancelEvent.defaultPrevented).toBe(true);
  dialog.click();
  expect(onCloseEditor).not.toHaveBeenCalled();

  heldSave.resolve(json({ ...route, etag: 'etag-2' }));
  await eventually(() => expect(onSaved).toHaveBeenCalledOnce());
});
