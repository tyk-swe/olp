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
import { buildCodeDirectory } from './inventory';
import RouteEditor from '#lib/features/code-mode/routes/RouteEditor.svelte';
import SetupWizardAccountStep from '#lib/features/code-mode/setup/SetupWizardAccountStep.svelte';
import {
  runWizardProvision,
  validateWizardStep2,
  type WizardSubmission
} from '#lib/features/code-mode/setup/setupWizard.js';
import { codeAccount, codeClientConfiguration, codePool, codeRoute } from './test/fixtures';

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

it('resolves pool names and exposes Connect client and Publish changes on routes', async () => {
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

  const { target } = mountWithState(CodeManagement, managementProps('routes', { onQuickSetup: vi.fn() }), {
    attach: true
  });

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

it('offers Quick setup in the empty routes state', async () => {
  const onQuickSetup = vi.fn();
  serve(() => json({ items: [] }), ['read', 'configure']);
  const { target } = mountWithState(CodeManagement, managementProps('routes', { onQuickSetup }), { attach: true });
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

it('reconciles pool edits on wizard retry and requires Antigravity opt-in', async () => {
  const baseSubmission = wizardSubmission({
    models: ['gemini-2.5-pro'],
    poolMode: 'new',
    selectedPoolId: '',
    poolName: 'My Pool',
    keyIds: ['key-1'],
    routeSlug: 'ag-coding',
    translationProvider: 'Antigravity'
  });
  expect(validateWizardStep2(baseSubmission)).toContain('Antigravity');
  expect(validateWizardStep2({ ...baseSubmission, translation: true })).toBeNull();

  const poolBodies: unknown[] = [];
  let routeCreates = 0;
  serve(
    routes({
      'POST /api/v1/code/pools': async (request) => {
        poolBodies.push(await request.json());
        return { id: 'pool-created', kind: 'personal', owner_user_id: 'user-1', etag: 'pool-etag-1' };
      },
      'PUT /api/v1/code/pools/pool-created': async (request) => {
        poolBodies.push(await request.json());
        return { id: 'pool-created', kind: 'personal', owner_user_id: 'user-1', etag: 'pool-etag-2' };
      },
      'POST /api/v1/code/routes': async (request) => {
        routeCreates += 1;
        if (routeCreates === 1) return problem(409, 'Slug already exists');
        expect(((await request.json()) as { translation?: boolean }).translation).toBe(true);
        return { id: 'route-created', slug: 'ag-coding-2', etag: 'r-1' };
      },
      'POST /api/v1/code/routes/route-created/publish': {
        id: 'route-created',
        slug: 'ag-coding-2',
        revision: 1,
        etag: 'r-2'
      }
    })
  );

  let progress = { account: null, pool: null, route: null };
  await expect(
    runWizardProvision(
      { ...baseSubmission, translation: true },
      'req-1',
      progress,
      (next) => (progress = next as typeof progress)
    )
  ).rejects.toThrow();

  await runWizardProvision(
    { ...baseSubmission, translation: true, keyIds: ['key-1', 'key-2'], routeSlug: 'ag-coding-2' },
    'req-2',
    progress,
    (next) => (progress = next as typeof progress)
  );
  expect(poolBodies).toHaveLength(2);
  expect((poolBodies[1] as { api_key_ids: string[] }).api_key_ids).toEqual(['key-1', 'key-2']);
});

it('keeps a Gemini draft editable without publishing until translation is enabled', async () => {
  const current = codeRoute({ models: ['shared'] });
  const account = codeAccount({
    credential_id: null,
    adapter: 'magpie-gemini-' + 'a'.repeat(32),
    models: current.models,
    runner: {
      billing: 'included',
      placement: 'managed',
      provider: 'sample',
      online: true,
      build_digest: 'a'.repeat(64)
    }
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
  await Promise.resolve();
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

it('publishes only approved Gemini models through an existing share after explicit translation opt-in', async () => {
  const account = codeAccount({
    name: 'Laptop',
    credential_id: null,
    adapter: 'magpie-gemini-' + 'a'.repeat(32),
    models: ['private', 'shared'],
    runner: { billing: 'included', placement: 'paired', provider: 'sample', online: true, build_digest: 'a'.repeat(64) }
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
  await eventually(() => expect(findButton(target, 'Use existing account (1)')).toBeDefined());
  clickButton(target, 'Use existing account (1)');
  clickButton(target, 'Continue');
  await eventually(() => expect(target.textContent).toContain('Approved'));
  expect(target.textContent).not.toContain('Disconnected');
  expect(target.textContent).not.toContain('Create new pool');
  clickButton(target, 'Create & publish route');
  await eventually(() =>
    expect(target.textContent).toContain('Enable protocol translation so clients can use this Google Gemini route')
  );
  expect(save).not.toHaveBeenCalled();
  findControl(target, 'Translate between client protocols', HTMLInputElement).click();
  clickButton(target, 'Create & publish route');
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

  await eventually(() => expect(findButton(target, 'Use existing account (1)')).toBeDefined());
  clickButton(target, 'Use existing account (1)');
  await eventually(() => expect(target.textContent).toContain('Codex One'));
  clickButton(target, 'Continue');

  await eventually(() => expect(findButton(target, 'Use existing pool')).toBeDefined());
  clickButton(target, 'Use existing pool');
  await eventually(() => expect(target.textContent).toContain('Matching Pool'));
  expect(target.textContent).not.toContain('Unrelated Pool');

  const translation = findControl(target, 'Translate between client protocols', HTMLInputElement);
  assert.instanceOf(translation, HTMLInputElement);
  translation.click();
  clickButton(target, 'Create & publish route');
  await eventually(() => expect(findButton(target, 'Publishing…')?.disabled).toBe(true));

  const dialog = target.querySelector<HTMLDialogElement>('dialog');
  assert.instanceOf(dialog, HTMLDialogElement);
  const cancelEvent = new Event('cancel', { cancelable: true });
  dialog.dispatchEvent(cancelEvent);
  expect(cancelEvent.defaultPrevented).toBe(true);
  dialog.click();
  expect(onClose).not.toHaveBeenCalled();

  heldRoute.resolve(json({ id: 'route-1', slug: 'codex-coding', etag: 'r-1' }));
  await eventually(() => expect(target.textContent).toContain('/code/codex-coding is ready'));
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
  expect(findButton(target, 'Connect new subscription')?.disabled).toBe(true);
  expect(findButton(target, 'Use existing account (1)')?.disabled).toBe(true);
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

  const submission = wizardSubmission();

  let progress: { account: null; pool: null; route: CodeRoute | null; pendingPublishRequestId?: string | null } = {
    account: null,
    pool: null,
    route: null
  };

  await expect(
    runWizardProvision(submission, 'req-1', progress, (next) => {
      progress = next as typeof progress;
    })
  ).rejects.toThrow();
  expect(progress.pendingPublishRequestId).toBe('req-1-publish');

  const published = await runWizardProvision(submission, 'req-2', progress, (next) => {
    progress = next as typeof progress;
  });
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
