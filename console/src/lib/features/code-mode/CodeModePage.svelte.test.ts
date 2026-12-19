import { flushSync, getAllContexts, mount, unmount, type ComponentProps } from 'svelte';
import { assert, expect, it, onTestFinished, vi } from 'vitest';
import { confirmAction } from '#lib/components/confirm.js';
import { emptyCursorHistory } from '#lib/listing/pagination.js';
import { COLLECTION_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountState, mountWithState, setFieldValue } from '#test/mount.js';
import type { CodeRoute } from './api';
import ClientConfiguration from '#lib/features/code-mode/clients/ClientConfiguration.svelte';
import CodeManagement from './CodeManagement.svelte';
import CodeDiagnostics from '#lib/features/code-mode/diagnostics/CodeDiagnostics.svelte';
import CodeManagementDialogs from './CodeManagementDialogs.svelte';
import CodeRewritingFields from '#lib/features/code-mode/routes/CodeRewritingFields.svelte';
import CodeRouteList from '#lib/features/code-mode/routes/CodeRouteList.svelte';
import CodeSetupWizard from '#lib/features/code-mode/setup/CodeSetupWizard.svelte';
import { buildCodeDirectory, suggestedAdapterModels } from './inventory';
import RouteEditor from '#lib/features/code-mode/routes/RouteEditor.svelte';
import SetupWizardAccountStep from '#lib/features/code-mode/setup/SetupWizardAccountStep.svelte';
import {
  runWizardProvision,
  validateWizardStep2,
  type WizardProgress,
  type WizardSubmission
} from '#lib/features/code-mode/setup/setupWizard.js';
import {
  pluginBuild,
  codeRunner,
  codeRunnerAccount,
  codeAccount,
  codeClientConfiguration,
  codePool,
  codeRoute
} from './test/fixtures';

vi.mock('#lib/components/confirm.js', () => ({ confirmAction: vi.fn() }));

function wizardSubmission(overrides: Partial<WizardSubmission> = {}): WizardSubmission {
  return {
    projectId: 'atlas',
    userId: 'user-1',
    accountMode: 'existing',
    selectedAccountId: 'acc-1',
    providerId: '',
    credentialId: '',
    accountName: '',
    models: ['gpt-5.4'],
    poolMode: 'existing',
    selectedPoolId: 'pool-1',
    poolName: '',
    poolKind: 'personal',
    keyIds: [],
    routeSlug: 'codex-coding',
    translationProvider: null,
    translation: false,
    ...overrides
  };
}

function wizardPlan(input: WizardSubmission) {
  const checked = validateWizardStep2(input);
  assert(checked.ok);
  return checked.value;
}

type ManagementProps = ComponentProps<typeof CodeManagement>;
type EditorProps = ComponentProps<typeof RouteEditor>;

function managementProps(kind: ManagementProps['kind'], overrides: Partial<ManagementProps> = {}): ManagementProps {
  return {
    projectId: 'atlas',
    kind,
    allowed: true,
    gatewayURL: 'https://olp.example',
    onGatewayURLChange: vi.fn(),
    onDraftChange: vi.fn(),
    ...overrides
  };
}

function editorProps(overrides: Partial<EditorProps> = {}): EditorProps {
  return {
    projectId: 'atlas',
    pools: [codePool({ kind: 'shared' })],
    accounts: [codeAccount()],
    allowed: true,
    onDraftChange: vi.fn(),
    onSaved: vi.fn(async () => undefined),
    onCancel: vi.fn(),
    ...overrides
  };
}

it('shares complete project inventories across code-mode views', async () => {
  const inventoryReads = { accounts: 0, pools: 0, routes: 0 };
  const inventoryRequest = (url: URL) =>
    url.searchParams.get('project_id') === 'atlas' && url.searchParams.get('limit') === String(COLLECTION_PAGE_SIZE);
  serve(
    routes({
      'GET /api/v1/code/accounts': (request) => {
        if (!inventoryRequest(new URL(request.url))) return { items: [] };
        inventoryReads.accounts += 1;
        return { items: [codeAccount({ name: 'Shared subscription account' })] };
      },
      'GET /api/v1/code/pools': (request) => {
        if (!inventoryRequest(new URL(request.url))) return { items: [] };
        inventoryReads.pools += 1;
        return { items: [codePool({ name: 'Shared subscription pool' })] };
      },
      'GET /api/v1/code/routes': (request) => {
        if (!inventoryRequest(new URL(request.url))) return { items: [codeRoute({ slug: 'shared-coding' })] };
        inventoryReads.routes += 1;
        return { items: [codeRoute({ slug: 'shared-coding' })] };
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountState(
    ({ target: root }) => {
      const context = getAllContexts();
      const sharedManagement = managementProps('routes', { allowed: false });
      const mounted = [
        mount(CodeManagement, { target: root, props: sharedManagement, context }),
        mount(CodeManagement, { target: root, props: { ...sharedManagement, kind: 'budgets' as const }, context }),
        mount(CodeDiagnostics, {
          target: root,
          props: { projectId: 'atlas', kind: 'attempts' as const, allowed: false },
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

it('resolves pool names and exposes Connect and Publish changes on routes', async () => {
  serve(
    routes({
      'GET /api/v1/code/routes': {
        items: [codeRoute({ revision: 2, revision_id: 'rev-2', has_unpublished_changes: true })]
      },
      'GET /api/v1/code/pools': { items: [codePool({ name: 'Engineering Subscriptions', api_key_ids: ['key-1'] })] },
      'GET /api/v1/code/accounts': { items: [codeAccount({ name: 'Primary Codex' })] }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(CodeManagement, managementProps('routes'), { attach: true });

  await eventually(() => {
    expect(target.textContent).toContain('Engineering Subscriptions');
    expect(target.textContent).toContain('Unpublished changes · Rev 2');
  });
  expect(target.textContent).not.toContain('pool-1');
  expect(findButton(target, 'Connect')).toBeDefined();
  expect(findButton(target, 'Publish changes')).toBeDefined();
});

it('keeps an unsaved pool when refreshing its account choices fails', async () => {
  let accountReadFails = false;
  serve(
    routes({
      'GET /api/v1/code/accounts': () => (accountReadFails ? problem(503, 'Accounts unavailable') : { items: [] })
    }),
    ['read', 'configure']
  );
  const { target, client } = mountWithState(CodeManagement, managementProps('pools'), { attach: true });
  await eventually(() => assert.isDefined(findButton(target, 'Create pool')));
  clickButton(target, 'Create pool');
  const name = await eventually(() => {
    const field = findControl(target, 'Pool name');
    assert.instanceOf(field, HTMLInputElement);
    return field;
  });
  setFieldValue(name, 'On-call pool');

  accountReadFails = true;
  await client.refetchQueries();
  await eventually(() => expect(findButton(target, 'Retry choices')).toBeDefined());
  expect(findControl(target, 'Pool name')?.value).toBe('On-call pool');

  accountReadFails = false;
  clickButton(target, 'Retry choices');
  await eventually(() => expect(findButton(target, 'Retry choices')).toBeUndefined());
  expect(findControl(target, 'Pool name')?.value).toBe('On-call pool');
});

it('clears the unsaved setup warning when navigating away from empty routes', async () => {
  serve(() => json({ items: [] }), ['read', 'configure']);
  const onDraftChange = vi.fn();
  const { target, unmount } = mountWithState(CodeManagement, managementProps('routes', { onDraftChange }), {
    attach: true
  });
  await eventually(() => assert.isDefined(findButton(target, 'Set up a client')));
  clickButton(target, 'Set up a client');
  for (const label of ['Kimi Code CLI', 'Qwen Code', 'Pi', 'OpenCode']) {
    const choice = findControl(target, label, HTMLInputElement);
    choice.click();
    flushSync();
    expect(choice.checked).toBe(true);
  }
  await eventually(() => expect(onDraftChange).toHaveBeenLastCalledWith(true));
  await unmount();
  expect(onDraftChange).toHaveBeenLastCalledWith(false);
});

it('checks the chosen client before publishing and carries its translation choice through to setup', async () => {
  const account = codeAccount({ models: ['coding-main'] });
  const pool = codePool({ api_key_ids: ['permitted'] });
  const route = codeRoute({ slug: 'codex-coding', models: account.models, translation: true });
  const savePool = vi.fn<(request: Request) => typeof pool>(() => pool);
  const save = vi.fn<(request: Request) => typeof route>(() => route);
  const configure = vi.fn<(request: Request) => ReturnType<typeof codeClientConfiguration>>(() =>
    codeClientConfiguration({
      client: 'opencode',
      supported_clients: ['codex', 'opencode'],
      file: 'opencode.json',
      format: 'json',
      configuration: '{}'
    })
  );
  const key = { project_id: 'atlas', created_by: 'owner', name: 'Laptop', scopes: ['inference'], allowed_routes: [] };
  serve(
    routes({
      'GET /api/v1/code/accounts': { items: [account] },
      'GET /api/v1/api-keys': {
        items: [
          { ...key, id: 'permitted', allowed_route_groups: ['tools'] },
          { ...key, id: 'other', name: 'Build', allowed_routes: ['build'] },
          { ...key, id: 'paused', name: 'Paused', paused_at: '2020-01-01T00:00:00Z' }
        ]
      },
      'GET /api/v1/projects/atlas/route-groups': { groups: { tools: [route.slug] } },
      'POST /api/v1/code/client-compatibility': async (request) => {
        expect(await request.json()).toEqual({
          project_id: account.project_id,
          adapter: account.adapter,
          models: account.models
        });
        return {
          models: [{ model: account.models[0], native_clients: ['codex'], translated_clients: ['codex', 'opencode'] }]
        };
      },
      'POST /api/v1/code/pools': savePool,
      'POST /api/v1/code/routes': save,
      'POST /api/v1/code/routes/route-1/publish': route,
      'GET /api/v1/code/routes/route-1/client-config': configure
    }),
    ['read', 'keys', 'configure']
  );
  const { target } = mountWithState(
    CodeSetupWizard,
    { projectId: 'atlas', gatewayURL: 'https://olp.example', onGatewayURLChange: vi.fn(), onClose: vi.fn() },
    { attach: true }
  );
  findControl(target, 'OpenCode').click();
  await eventually(() => expect(findControl(target, 'Subscription account', HTMLSelectElement).value).toBe(account.id));
  clickButton(target, 'Continue');
  await eventually(() => expect(findControl(target, 'Laptop', HTMLInputElement).checked).toBe(true));
  await eventually(() =>
    expect(findControl(target, 'Translate between client protocols', HTMLInputElement).checked).toBe(true)
  );
  expect(findButton(target, 'Create and publish')?.disabled).toBe(false);
  expect(target.textContent).not.toContain('Paused');
  expect(target.textContent).not.toContain('Build');
  findControl(target, 'Translate between client protocols').click();
  flushSync();
  expect(target.textContent).toContain('Enable translation to use OpenCode');
  expect(findButton(target, 'Create and publish')?.disabled).toBe(true);
  expect(savePool).not.toHaveBeenCalled();
  findControl(target, 'Translate between client protocols').click();
  flushSync();
  clickButton(target, 'Create and publish');
  await eventually(() => expect(target.textContent).toContain('opencode.json'));
  expect(await savePool.mock.calls[0][0].json()).toMatchObject({
    api_key_ids: ['permitted'],
    kind: 'personal',
    owner_user_id: 'owner'
  });
  expect(await save.mock.calls[0][0].json()).toMatchObject({ translation: true, models: account.models });
  expect(new URL(configure.mock.calls[0][0].url).searchParams.get('client')).toBe('opencode');
});

it('offers key creation for a new pool without matching keys and respects assigning later', async () => {
  serve(routes({ 'GET /api/v1/code/accounts': { items: [codeAccount()] }, 'GET /api/v1/api-keys': { items: [] } }), [
    'read',
    'keys',
    'configure'
  ]);
  const { target } = mountWithState(
    CodeSetupWizard,
    { projectId: 'atlas', gatewayURL: '', onGatewayURLChange: vi.fn(), onClose: vi.fn() },
    { attach: true }
  );
  await eventually(() => expect(findControl(target, 'Subscription account', HTMLSelectElement).value).toBe('acc-1'));
  clickButton(target, 'Continue');
  expect(target.querySelector<HTMLInputElement>('input[name=setup-key]:checked')?.value).toBe('create');
  expect(findButton(target, 'Create and publish')?.disabled).toBe(false);
  findControl(target, 'Assign keys later').click();
  flushSync();
  clickButton(target, 'Back');
  clickButton(target, 'Continue');
  expect(findControl(target, 'Assign keys later', HTMLInputElement).checked).toBe(true);
});

it('suggests starter models for a first subscription and only creates the account with confirmed IDs', async () => {
  const [starter] = suggestedAdapterModels([], 'codex');
  const provider = { id: 'connection', name: 'Personal', kind: 'plugin', project_id: 'atlas' };
  const saveAccount = vi.fn<(request: Request) => ReturnType<typeof codeAccount>>(() => codeAccount());
  serve(
    routes({
      'GET /api/v1/code/accounts': { items: [] },
      'GET /api/v1/providers': { items: [provider] },
      'GET /api/v1/providers/connection': {
        ...provider,
        configuration: { kind: 'plugin', profile_id: 'codex-subscription', auth_mode: 'grant' }
      },
      'GET /api/v1/providers/connection/credentials': {
        items: [{ id: 'credential', grant: { principal: 'alex' }, version: 1 }]
      },
      'POST /api/v1/code/accounts': saveAccount,
      'POST /api/v1/code/pools': codePool(),
      'POST /api/v1/code/routes': codeRoute(),
      'POST /api/v1/code/routes/route-1/publish': codeRoute(),
      'GET /api/v1/code/routes/route-1/client-config': codeClientConfiguration()
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(
    CodeSetupWizard,
    { projectId: 'atlas', gatewayURL: 'https://olp.example', onGatewayURLChange: vi.fn(), onClose: vi.fn() },
    { attach: true }
  );
  const picker = await eventually(() => findControl(target, 'Subscription connection', HTMLSelectElement));
  await eventually(() => expect(picker.textContent).toContain(provider.name));
  setFieldValue(picker, provider.id);
  await eventually(() => expect(target.textContent).toContain('Signed in as alex'));
  await eventually(() => expect(findButton(target, `+ ${starter}`)).toBeDefined());
  clickButton(target, 'Continue');
  expect(saveAccount).not.toHaveBeenCalled();
  clickButton(target, `+ ${starter}`);
  clickButton(target, 'Continue');
  expect(findControl(target, 'Assign keys later', HTMLInputElement).checked).toBe(true);
  flushSync();
  clickButton(target, 'Create and publish');
  await eventually(() => expect(target.textContent).toContain('Assign an API key'));
  expect(await saveAccount.mock.calls[0][0].json()).toMatchObject({
    credential_id: 'credential',
    provider_id: provider.id,
    name: provider.name,
    models: [starter]
  });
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
  const glmPool = codePool({ id: 'pool-glm', name: 'GLM Pool', kind: 'shared', account_ids: ['acc-glm'] });
  serve(routes({ 'GET /api/v1/code/accounts': { items: [codexAccount] } }));
  const codexPool = codePool({ id: 'pool-codex', name: 'Codex Pool', kind: 'personal', account_ids: ['acc-codex'] });

  const { target } = mountWithState(
    RouteEditor,
    editorProps({ pools: [glmPool, codexPool], accounts: [glmAccount, codexAccount] }),
    { attach: true }
  );

  const poolSelect = findControl(target, 'Account pool', HTMLSelectElement);
  assert.instanceOf(poolSelect, HTMLSelectElement);
  setFieldValue(poolSelect, 'pool-glm', 'change');

  await eventually(() => expect(target.textContent).toContain('glm-5.4'));
  expect(target.querySelector('#code-codex-cli-identity')).toBeNull();

  setFieldValue(poolSelect, 'pool-codex', 'change');
  await eventually(() => expect(target.querySelector('#code-codex-cli-identity')).not.toBeNull());
  expect(target.querySelector('[aria-label="Exposed models"] [role="listitem"]')?.textContent).toContain(
    codexAccount.models[0]
  );
});

it('renders the olp code-setup CLI command with the route slug for Codex', async () => {
  serve(
    routes({
      'GET /api/v1/code/routes/route-1/client-config': codeClientConfiguration({
        qualification_gaps: ['Fixture coverage only.']
      })
    })
  );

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
  serve(() => problem(400, 'Use HTTPS, or HTTP on loopback for local development.'));
  const route = codeRoute();
  const onGatewayURLChange = vi.fn();
  const { target } = mountWithState(
    ClientConfiguration,
    { route, gatewayURL: 'http://bad.example', onGatewayURLChange },
    { attach: true }
  );
  const gatewayInput = await eventually(() => {
    const input = findControl(target, 'Public gateway URL');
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
    routes({
      'PUT /api/v1/code/routes/route-1': async (request) => {
        expect(await request.json()).toMatchObject({ translation: true });
        ifMatchHeaders.push(request.headers.get('If-Match') ?? '');
        return codeRoute({ codex_cli_identity: true, etag: `etag-${ifMatchHeaders.length + 1}` });
      },
      'POST /api/v1/code/routes/route-1/publish': () => {
        publishAttempts += 1;
        if (publishAttempts === 1) return problem(400, 'Model unavailable in pool');
        return codeRoute({
          revision: 2,
          revision_id: 'rev-2',
          published_at: '2026-12-02T00:00:00Z',
          etag: 'etag-final'
        });
      }
    }),
    ['read', 'configure']
  );

  const current = codeRoute({ codex_cli_identity: true });
  const onDraftChange = vi.fn();
  const onSaved = vi.fn(async () => undefined);
  vi.mocked(confirmAction).mockResolvedValueOnce(false).mockResolvedValueOnce(true).mockResolvedValueOnce(true);

  const { target } = mountWithState(RouteEditor, editorProps({ current, onDraftChange, onSaved }), { attach: true });

  const translation = findControl(target, 'Translate between client protocols', HTMLInputElement);
  assert.instanceOf(translation, HTMLInputElement);
  translation.click();
  flushSync();
  expect(onDraftChange).toHaveBeenLastCalledWith(true);

  clickButton(target, 'Save & publish');
  await eventually(() => expect(confirmAction).toHaveBeenCalledTimes(1));
  expect(ifMatchHeaders).toEqual([]);
  expect(onDraftChange).toHaveBeenLastCalledWith(true);

  clickButton(target, 'Save & publish');
  await eventually(() => expect(target.textContent).toContain('Model unavailable in pool'));
  expect(ifMatchHeaders).toEqual(['"etag-1"']);

  clickButton(target, 'Save & publish');
  await eventually(() => expect(onSaved).toHaveBeenCalledOnce());
  expect(ifMatchHeaders).toEqual(['"etag-1"', '"etag-2"']);
});

it('rejects incomplete wizard selections and invalid new accounts before provisioning', () => {
  expect(validateWizardStep2(wizardSubmission({ selectedAccountId: '' })).ok).toBe(false);
  expect(validateWizardStep2(wizardSubmission({ selectedPoolId: '' })).ok).toBe(false);
  expect(
    validateWizardStep2(
      wizardSubmission({
        accountMode: 'new',
        accountName: 'Coding',
        providerId: 'provider',
        poolMode: 'new',
        poolName: 'Pool'
      })
    )
  ).toMatchObject({ ok: false, formError: 'Sign in or select an enrolled credential first.' });
});

it('saves normalized wizard requests and reconciles account and pool edits after a route conflict', async () => {
  const input = wizardSubmission({
    accountMode: 'new',
    accountName: '  Coding  ',
    providerId: 'provider',
    credentialId: 'credential',
    models: ['  native-a, native-b  '],
    poolMode: 'new',
    poolName: ' My Pool ',
    keyIds: ['key-1'],
    routeSlug: 'ag-coding',
    translationProvider: 'Antigravity'
  });
  const account = codeAccount({ id: 'saved-account' });
  const pool = codePool({ id: 'saved-pool', owner_user_id: 'saved-owner' });
  const route = codeRoute({ slug: 'ag-coding-2' });
  const createAccount = vi.fn<(request: Request) => typeof account>(() => account);
  const updateAccount = vi.fn<(request: Request) => typeof account>(() => account);
  const createPool = vi.fn<(request: Request) => typeof pool>(() => pool);
  const updatePool = vi.fn<(request: Request) => typeof pool>(() => pool);
  const createRoute = vi
    .fn<(request: Request) => Response>(() => json(route))
    .mockImplementationOnce(() => problem(409, 'Slug already exists'));
  serve(
    routes({
      'POST /api/v1/code/accounts': createAccount,
      [`PUT /api/v1/code/accounts/${account.id}`]: updateAccount,
      'POST /api/v1/code/pools': createPool,
      [`PUT /api/v1/code/pools/${pool.id}`]: updatePool,
      'POST /api/v1/code/routes': createRoute,
      [`POST /api/v1/code/routes/${route.id}/publish`]: route
    })
  );

  const progress = vi.fn<(next: WizardProgress) => void>();
  await expect(
    runWizardProvision(wizardPlan(input), 'req-1', { account: null, pool: null, route: null }, progress)
  ).rejects.toMatchObject({ problem: { status: 409 } });
  const partial = progress.mock.lastCall?.[0];
  assert(partial);
  const edited = wizardPlan({ ...input, accountName: ' Edited ', keyIds: ['key-2'], routeSlug: ' ag-coding-2 ' });
  await runWizardProvision(edited, 'req-2', partial, progress);

  const models = ['native-a', 'native-b'];
  expect(createAccount).toHaveBeenCalledOnce();
  expect(createPool).toHaveBeenCalledOnce();
  expect(updateAccount).toHaveBeenCalledOnce();
  expect(updatePool).toHaveBeenCalledOnce();
  expect(await createAccount.mock.calls[0][0].json()).toMatchObject({ name: 'Coding', models });
  expect(await updateAccount.mock.calls[0][0].json()).toMatchObject({ name: 'Edited', models });
  const membership = { account_ids: [account.id], account_weights: { [account.id]: 1 } };
  expect(await createPool.mock.calls[0][0].json()).toMatchObject({
    ...membership,
    name: 'My Pool',
    owner_user_id: input.userId,
    api_key_ids: input.keyIds
  });
  expect(await updatePool.mock.calls[0][0].json()).toMatchObject({
    ...membership,
    owner_user_id: pool.owner_user_id,
    api_key_ids: ['key-2']
  });
  expect(await createRoute.mock.calls[1][0].json()).toMatchObject({
    slug: route.slug,
    pool_id: pool.id,
    models,
    translation: true
  });
});

it('keeps a Gemini draft editable without publishing until translation is enabled', async () => {
  const current = codeRoute({ models: ['shared'] });
  const account = codeRunnerAccount({
    adapter: 'magpie-gemini-' + 'a'.repeat(32),
    models: current.models,
    runner: { placement: 'managed' }
  });
  const save = vi.fn<(request: Request) => CodeRoute>(() => current);
  const publish = vi.fn(() => current);
  serve(routes({ 'PUT /api/v1/code/routes/route-1': save, 'POST /api/v1/code/routes/route-1/publish': publish }));
  const onSaved = vi.fn(async () => undefined);
  const { target } = mountWithState(RouteEditor, editorProps({ current, accounts: [account], onSaved }), {
    attach: true
  });
  expect(target.textContent).toContain('Enable protocol translation to publish this Google Gemini route');
  expect(target.textContent).not.toContain('owner of a paired computer');
  clickButton(target, 'Save & publish');
  await eventually(() =>
    expect(document.activeElement?.textContent).toBe('Enable protocol translation to publish this Google Gemini route.')
  );
  expect(save).not.toHaveBeenCalled();
  clickButton(target, 'Save draft');
  await eventually(() => expect(onSaved).toHaveBeenCalledOnce());
  expect(await save.mock.calls[0][0].json()).toMatchObject({ translation: false });
  expect(publish).not.toHaveBeenCalled();
  findControl(target, 'Translate between client protocols').click();
  clickButton(target, 'Save & publish');
  await eventually(() => expect(publish).toHaveBeenCalledOnce());
  expect(await save.mock.calls[1][0].json()).toMatchObject({ translation: true });
});

it('publishes only approved Gemini models through an existing share with automatic translation', async () => {
  const account = codeRunnerAccount({
    name: 'Laptop',
    adapter: 'magpie-gemini-' + 'a'.repeat(32),
    models: ['private', 'shared']
  });
  const published = codeRoute({ models: ['shared'], translation: true });
  const save = vi.fn<(request: Request) => CodeRoute>(() => published);
  const publish = vi.fn(() => published);
  serve(
    routes({
      'GET /api/v1/code/accounts': { items: [account] },
      'GET /api/v1/code/plugin-runners': { items: [] },
      'GET /api/v1/code/pools': {
        items: [
          codePool({ id: 'offline', name: 'Disconnected', runner_models: {} }),
          codePool({ kind: 'shared', name: 'Approved', runner_models: { [account.id]: ['shared'] } })
        ]
      },
      'POST /api/v1/code/routes': save,
      'POST /api/v1/code/routes/route-1/publish': publish,
      'GET /api/v1/code/routes/route-1/client-config': codeClientConfiguration()
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(
    CodeSetupWizard,
    { projectId: 'atlas', gatewayURL: '', onGatewayURLChange: vi.fn(), onClose: vi.fn() },
    { attach: true }
  );
  const accountPicker = await eventually(() => findControl(target, 'Subscription account', HTMLSelectElement));
  setFieldValue(accountPicker, 'acc-1');
  clickButton(target, 'Continue');
  await eventually(() => expect(target.textContent).toContain('Approved'));
  expect(target.textContent).not.toContain('Disconnected');
  expect(target.textContent).not.toContain('Create new pool');
  expect(findControl(target, 'Translate between client protocols', HTMLInputElement).checked).toBe(true);
  clickButton(target, 'Create and publish');
  await eventually(() => expect(save).toHaveBeenCalledOnce());
  await eventually(() => expect(publish).toHaveBeenCalledOnce());
  expect(await save.mock.calls[0][0].json()).toMatchObject({
    pool_id: 'pool-1',
    models: ['shared'],
    translation: true
  });
});

it('filters reusable pools by selected account, offers translation and prevents dismissal while provisioning', async () => {
  const heldRoute = Promise.withResolvers<Response>();
  const routeBodies: unknown[] = [];
  serve(
    routes({
      'GET /api/v1/code/accounts': { items: [codeAccount({ name: 'Codex One' })] },
      'GET /api/v1/code/pools': {
        items: [
          codePool({ id: 'pool-matching', name: 'Matching Pool' }),
          codePool({ id: 'pool-other', name: 'Unrelated Pool', kind: 'shared', account_ids: ['acc-other'] })
        ]
      },
      'POST /api/v1/code/routes': async (request) => {
        routeBodies.push(await request.json());
        return heldRoute.promise;
      },
      'POST /api/v1/code/routes/route-1/publish': codeRoute({
        slug: 'codex-coding',
        published_at: '2026-12-02T00:00:00Z',
        etag: 'r-2'
      }),
      'GET /api/v1/code/routes/route-1/client-config': codeClientConfiguration({
        route_slug: 'codex-coding',
        base_url: 'https://olp.example/code/codex-coding'
      })
    }),
    ['read', 'configure']
  );

  const onClose = vi.fn();
  const { target } = mountWithState(
    CodeSetupWizard,
    { projectId: 'atlas', gatewayURL: 'https://olp.example', onGatewayURLChange: vi.fn(), onClose },
    { attach: true }
  );

  const accountPicker = await eventually(() => findControl(target, 'Subscription account', HTMLSelectElement));
  setFieldValue(accountPicker, 'acc-1');
  await eventually(() => expect(target.textContent).toContain('Codex One'));
  clickButton(target, 'Continue');

  await eventually(() => expect(findControl(target, 'Use existing pool')).toBeDefined());
  findControl(target, 'Use existing pool').click();
  await eventually(() => expect(target.textContent).toContain('Matching Pool'));
  expect(target.textContent).not.toContain('Unrelated Pool');

  const translation = findControl(target, 'Translate between client protocols', HTMLInputElement);
  assert.instanceOf(translation, HTMLInputElement);
  translation.click();
  clickButton(target, 'Create and publish');
  await eventually(() => expect(findButton(target, 'Publishing…')?.disabled).toBe(true));

  const dialog = target.querySelector<HTMLDialogElement>('dialog');
  assert.instanceOf(dialog, HTMLDialogElement);
  const cancelEvent = new Event('cancel', { cancelable: true });
  dialog.dispatchEvent(cancelEvent);
  expect(cancelEvent.defaultPrevented).toBe(true);
  dialog.click();
  expect(onClose).not.toHaveBeenCalled();

  heldRoute.resolve(json({ id: 'route-1', slug: 'codex-coding', etag: 'r-1' }));
  await eventually(() => expect(target.textContent).toContain('Assign an API key'));
  expect(routeBodies).toEqual([expect.objectContaining({ translation: true })]);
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
      modelPools: [{ id: 'p1', publicModel: 'team-code', targets: ['gpt-5.4', 'gpt-5.4-mini'] }],
      recoveryAttempts: 1,
      models: ['gpt-5.4', 'gpt-5.4-mini']
    },
    { attach: true }
  );
  const select = target.querySelector<HTMLSelectElement>('select[aria-label="Public model"]');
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
  expect(findControl(target, 'Subscription account', HTMLSelectElement).disabled).toBe(true);
  expect(findControl(target, 'Choose later').matches(':disabled')).toBe(true);
});

it('keeps the saved route address when switching accounts after a rejected publication', async () => {
  const first = codeAccount();
  const second = codeAccount({ id: 'acc-2', adapter: 'claude', models: ['replacement'] });
  const draft = codeRoute({ slug: 'work', published_at: null });
  const update = vi.fn<(request: Request) => CodeRoute>(() => draft);
  const publish = vi
    .fn(() => json(codeRoute({ slug: draft.slug })))
    .mockImplementationOnce(() => problem(422, 'Change account'));
  serve(
    routes({
      'GET /api/v1/code/accounts': { items: [first, second] },
      'POST /api/v1/code/pools': codePool(),
      'PUT /api/v1/code/pools/pool-1': codePool({ account_ids: [second.id] }),
      'POST /api/v1/code/routes': draft,
      'PUT /api/v1/code/routes/route-1': update,
      'POST /api/v1/code/routes/route-1/publish': publish,
      'GET /api/v1/code/routes/route-1/client-config': codeClientConfiguration()
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(
    CodeSetupWizard,
    { projectId: 'atlas', gatewayURL: 'https://olp.example', onGatewayURLChange: vi.fn(), onClose: vi.fn() },
    { attach: true }
  );
  setFieldValue(await eventually(() => findControl(target, 'Subscription account', HTMLSelectElement)), first.id);
  clickButton(target, 'Continue');
  setFieldValue(findControl(target, 'Route slug'), draft.slug);
  findControl(target, 'Assign keys later').click();
  flushSync();
  clickButton(target, 'Create and publish');
  await eventually(() => expect(target.textContent).toContain('Change account'));
  clickButton(target, 'Back');
  setFieldValue(findControl(target, 'Subscription account', HTMLSelectElement), second.id);
  clickButton(target, 'Continue');
  clickButton(target, 'Create and publish');
  await eventually(() => expect(publish).toHaveBeenCalledTimes(2));
  expect(await update.mock.calls[0][0].json()).toMatchObject({ slug: draft.slug, models: second.models });
});

it('resumes pending wizard publication without rewriting the route after an uncertain failure', async () => {
  const calls: string[] = [];
  const publishKeys: string[] = [];
  let publishAttempts = 0;
  serve(
    routes({
      'POST /api/v1/code/routes': (request) => {
        calls.push(`${request.method} ${new URL(request.url).pathname}`);
        return { id: 'route-1', slug: 'codex-coding', etag: 'r-1' };
      },
      'POST /api/v1/code/routes/route-1/publish': (request) => {
        calls.push(`${request.method} ${new URL(request.url).pathname}`);
        publishAttempts += 1;
        publishKeys.push(request.headers.get('Idempotency-Key') ?? '');
        if (publishAttempts === 1) return problem(504, 'Gateway timeout');
        return codeRoute({ slug: 'codex-coding', published_at: '2026-12-02T00:00:00Z', etag: 'r-2' });
      }
    })
  );

  const submission = wizardPlan(wizardSubmission());

  let progress: WizardProgress = { account: null, pool: null, route: null };

  await expect(
    runWizardProvision(submission, 'req-1', progress, (next) => {
      progress = next;
    })
  ).rejects.toMatchObject({ problem: { status: 504 } });
  expect(progress.pendingPublish?.requestId).toBe('req-1-publish');

  const published = await runWizardProvision(submission, 'req-2', progress, (next) => {
    progress = next;
  });
  expect(published.revision).toBe(1);
  expect(progress.pendingPublish).toBeUndefined();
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
    routes({
      'PUT /api/v1/code/routes/route-1': (request) => {
        calls.push(`${request.method} ${new URL(request.url).pathname}`);
        return codeRoute({ etag: 'etag-2' });
      },
      'POST /api/v1/code/routes/route-1/publish': (request) => {
        calls.push(`${request.method} ${new URL(request.url).pathname}`);
        publishAttempts += 1;
        publishKeys.push(request.headers.get('Idempotency-Key') ?? '');
        if (publishAttempts === 1) return problem(504, 'Gateway timeout');
        return codeRoute({ revision: 2, revision_id: 'rev-2', published_at: '2026-12-02T00:00:00Z', etag: 'etag-3' });
      }
    }),
    ['read', 'configure']
  );

  const current = codeRoute();
  const onSaved = vi.fn(async () => undefined);

  const { target } = mountWithState(RouteEditor, editorProps({ current, onSaved }), { attach: true });

  clickButton(target, 'Save & publish');
  await eventually(() => expect(findButton(target, 'Retry publish')).toBeDefined());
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
  const route = codeRoute({ revision: 2, revision_id: 'rev-2', has_unpublished_changes: false });
  const { target } = mountWithState(
    CodeRouteList,
    {
      query: {
        data: { items: [route], nextCursor: null },
        error: null,
        isError: false,
        isFetching: false,
        isPending: false,
        refetch: async () => {}
      },
      paging: emptyCursorHistory(),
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
    routes({
      'PUT /api/v1/code/routes/route-1': () => heldSave.promise,
      'POST /api/v1/code/routes/route-1/publish': codeRoute({
        revision: 2,
        revision_id: 'rev-2',
        published_at: '2026-12-02T00:00:00Z',
        etag: 'etag-3'
      })
    }),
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

  await eventually(() => expect(findButton(target, 'Save & publish')?.disabled).toBe(false));
  clickButton(target, 'Save & publish');
  await eventually(() => expect(findButton(target, 'Publishing…')?.disabled).toBe(true));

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

it('stages a community build, follows live startup and publishes the activated account without leaving setup', async () => {
  const events = new EventTarget();
  const close = vi.fn();
  const connected = vi.fn();
  vi.stubGlobal(
    'EventSource',
    class {
      constructor(url: string) {
        connected(url);
      }
      addEventListener = events.addEventListener.bind(events);
      close = close;
    }
  );
  const build = pluginBuild({ community_package: 'package' });
  const adapter = 'magpie-chat-' + 'a'.repeat(32);
  const account = codeRunnerAccount({
    adapter,
    id: 'runner',
    name: 'Studio',
    runner: { placement: 'managed' },
    models: ['main', 'main-fast']
  });
  const status = {
    signed_in: false,
    methods: [{ type: 'api', label: 'Token' }],
    models: [],
    fallback: false,
    usage: false,
    actions: false,
    checkin: false,
    renews: false
  };
  const signed = { ...status, signed_in: true };
  const discovered = {
    ...signed,
    models: [...account.models, 'other'].map((id) => ({ id, protocol: 'chat' as const }))
  };
  const commands = vi.fn();
  const stage = vi.fn();
  const approval = vi.fn();
  const launch = vi.fn();
  const activate = vi.fn();
  const pool = vi.fn();
  const route = vi.fn();
  const published = codeRoute({ models: account.models, adapters: [adapter] });
  let online = false;
  serve(
    routes({
      'GET /api/v1/code/accounts': () => ({ items: activate.mock.calls.length ? [account] : [] }),
      'GET /api/v1/code/plugin-runtime': { enabled: true, healthy: true, driver: 'docker' },
      'GET /api/v1/code/plugin-builds': () => ({ items: approval.mock.calls.length ? [build] : [] }),
      'GET /api/v1/code/plugin-registry': {
        items: [
          {
            name: 'Studio plugin',
            package: 'package',
            description: 'Community',
            source: 'community:package',
            providers: ['sample'],
            auth_types: [],
            suggested_origins: []
          }
        ]
      },
      'POST /api/v1/code/plugin-stage-jobs': async (request) => {
        stage(await request.json());
        return { id: 'job' };
      },
      'GET /api/v1/code/plugin-stage-jobs/job': {
        status: 'ready',
        manifest: build.manifest,
        suggested_origins: [{ origin: 'https://api.test', confidence: 'high', reason: 'Provider API' }]
      },
      'POST /api/v1/code/plugin-stage-jobs/job/approve': async (request) => {
        approval(await request.json());
        return build;
      },
      'POST /api/v1/code/plugin-runners/managed': async (request) => {
        launch(await request.json());
        return { id: account.id };
      },
      'GET /api/v1/code/plugin-runners': () => ({
        items: [
          codeRunner({
            project_id: 'atlas',
            execution_mode: 'container',
            runtime_state: online ? 'running' : 'starting',
            online,
            signed_in: commands.mock.calls.length > 0,
            status: commands.mock.calls.length > 1 ? discovered : commands.mock.calls.length ? signed : status
          })
        ]
      }),
      'POST /api/v1/code/plugin-runners/runner/commands': async (request) => {
        commands(await request.json());
        return { status: commands.mock.calls.length === 1 ? signed : discovered };
      },
      'POST /api/v1/code/plugin-runners/runner/activate': async (request) => {
        activate(await request.json());
        return { id: account.id };
      },
      'POST /api/v1/code/pools': async (request) => {
        pool(await request.json());
        return codePool({ account_ids: [account.id] });
      },
      'POST /api/v1/code/routes': async (request) => {
        route(await request.json());
        return published;
      },
      'POST /api/v1/code/routes/route-1/publish': published,
      'GET /api/v1/code/routes/route-1/client-config': codeClientConfiguration({ configuration: 'studio-snippet' })
    }),
    ['self', 'read', 'configure', 'manage_plugins']
  );
  const { target } = mountWithState(
    CodeSetupWizard,
    { projectId: 'atlas', gatewayURL: 'https://olp.example', onGatewayURLChange: vi.fn(), onClose: vi.fn() },
    { attach: true }
  );
  async function press(label: string) {
    await eventually(() => expect(findButton(target, label)?.disabled).toBe(false));
    clickButton(target, label);
  }
  await press('Connect a Magpie / community provider');
  findControl(target, 'Discover').click();
  await press('Install');
  await press('Approve installation');
  expect(stage).toHaveBeenCalledWith({ source: 'community:package', include_pi: false });
  await eventually(() =>
    expect(approval).toHaveBeenCalledWith({ egress_mode: 'allowlist', allowed_origins: ['https://api.test'] })
  );
  await eventually(() => expect(findButton(target, 'Add account')).toBeDefined());
  expect(findButton(target, 'Launch & Connect')).toBeUndefined();
  expect(launch).not.toHaveBeenCalled();
  expect(commands).not.toHaveBeenCalled();
  await press('Add account');
  await eventually(() => expect(findControl(target, 'Provider', HTMLSelectElement).value).toBe('sample'));
  expect(findControl(target, 'Approved build', HTMLSelectElement).selectedOptions[0].text).toContain('Studio plugin');
  expect(findControl(target, 'Account name').value).toBe('sample');
  expect(findControl(target, 'Options JSON', HTMLTextAreaElement).closest('details')?.open).toBe(false);
  expect(launch).not.toHaveBeenCalled();
  setFieldValue(findControl(target, 'Account name'), account.name);
  await press('Launch & Connect');
  await eventually(() => expect(connected).toHaveBeenCalledWith('/api/v1/code/plugin-runners/runner/events'));
  expect(launch).toHaveBeenCalledWith({
    project_id: 'atlas',
    build_id: 'build',
    provider: 'sample',
    name: account.name
  });
  expect(target.textContent).toContain('Starting');
  online = true;
  events.dispatchEvent(new Event('online'));
  await eventually(() => expect(findControl(target, 'Sign-in method', HTMLSelectElement).value).toBe('0'));
  expect(close).toHaveBeenCalled();
  await press('Sign in');
  setFieldValue(await eventually(() => findControl(target, 'Search models')), 'main');
  expect(close).toHaveBeenCalledOnce();
  expect(commands.mock.calls).toEqual([[{ kind: 'start', method: 0 }], [{ kind: 'refresh' }]]);
  await press('Select all');
  await press('Activate account');
  (await eventually(() => findControl(target, 'Assign keys later'))).click();
  expect(connected).toHaveBeenCalledOnce();
  expect(activate).toHaveBeenCalledWith({ models: account.models, protocol: 'chat', billing: 'included' });
  await press('Create and publish');
  await eventually(() => expect(target.textContent).toContain('studio-snippet'));
  expect(pool).toHaveBeenCalledWith(expect.objectContaining({ account_ids: [account.id] }));
  expect(route).toHaveBeenCalledWith(expect.objectContaining({ models: account.models }));
});
