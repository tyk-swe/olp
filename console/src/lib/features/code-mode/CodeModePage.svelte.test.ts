import { getAllContexts, mount, unmount, type ComponentProps } from 'svelte';
import { assert, expect, it, onTestFinished, vi } from 'vitest';
import { COLLECTION_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountState, mountWithState, setFieldValue } from '#test/mount.js';
import CodeManagement from './CodeManagement.svelte';
import CodeDiagnostics from '#lib/features/code-mode/diagnostics/CodeDiagnostics.svelte';
import CodePaidRoutingFields from '#lib/features/code-mode/routes/CodePaidRoutingFields.svelte';
import CodePublicationOptIns from '#lib/features/code-mode/routes/CodePublicationOptIns.svelte';
import CodeResearchFields from '#lib/features/code-mode/routes/CodeResearchFields.svelte';
import CodeRewritingFields from '#lib/features/code-mode/routes/CodeRewritingFields.svelte';
import PoolEditor from './PoolEditor.svelte';
import CodeSetupWizard from '#lib/features/code-mode/setup/CodeSetupWizard.svelte';
import SetupWizardAccountStep from '#lib/features/code-mode/setup/SetupWizardAccountStep.svelte';
import { codeAccount, codePool, codeRoute } from './test/fixtures';

vi.mock('#lib/components/confirm.js', () => ({ confirmAction: vi.fn() }));

type ManagementProps = ComponentProps<typeof CodeManagement>;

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

it('announces PoolEditor fieldset errors as alerts linked via aria-describedby', async () => {
  const manyAccountIds = Array.from({ length: 101 }, (_, index) => `acc-${index + 1}`);
  const manyKeyIds = Array.from({ length: 101 }, (_, index) => `key-${index + 1}`);
  serve(routes({ 'GET /api/v1/api-keys': { items: [] } }), ['read', 'configure']);

  const { target } = mountWithState(
    PoolEditor,
    {
      current: codePool({
        name: 'Oversized pool',
        kind: 'shared',
        owner_user_id: null,
        account_ids: manyAccountIds,
        api_key_ids: manyKeyIds
      }),
      projectId: 'atlas',
      accounts: [codeAccount({ id: 'acc-1', name: 'Codex One' })],
      allowed: true,
      onDraftChange: vi.fn(),
      onSaved: vi.fn(),
      onCancel: vi.fn()
    },
    { attach: true }
  );

  clickButton(target, 'Save');

  await eventually(() => {
    const accountsFieldset = Array.from(target.querySelectorAll('fieldset')).find((el) =>
      el.querySelector(':scope > legend')?.textContent?.includes('Assigned accounts')
    );
    const keysFieldset = Array.from(target.querySelectorAll('fieldset')).find((el) =>
      el.querySelector(':scope > legend')?.textContent?.includes('Authorized API keys')
    );
    const accountsError = accountsFieldset?.querySelector<HTMLElement>('.field-error[role="alert"]');
    const keysError = keysFieldset?.querySelector<HTMLElement>('.field-error[role="alert"]');

    expect(accountsError?.textContent).toBe('A pool accepts at most 100 accounts.');
    expect(accountsError?.id).toBeTruthy();
    expect(accountsFieldset?.getAttribute('aria-describedby')).toContain(accountsError?.id ?? '');
    const accountCheckbox = accountsFieldset?.querySelector<HTMLInputElement>('input[type="checkbox"]');
    expect(accountCheckbox?.getAttribute('aria-invalid')).toBe('true');
    expect(accountCheckbox?.getAttribute('aria-describedby')).toBe(accountsError?.id);

    expect(keysError?.textContent).toBe('A pool accepts at most 100 explicit keys.');
    expect(keysError?.id).toBeTruthy();
    expect(keysFieldset?.getAttribute('aria-describedby')).toContain(keysError?.id ?? '');
    const keyCheckbox = keysFieldset?.querySelector<HTMLInputElement>('input[type="checkbox"]');
    expect(keyCheckbox?.getAttribute('aria-invalid')).toBe('true');
    expect(keyCheckbox?.getAttribute('aria-describedby')).toBe(keysError?.id);
  });
});

it('announces CodeRewritingFields errors as alerts linked to controls', () => {
  const { target: disabledTarget } = mountWithState(CodeRewritingFields, {
    modelRewriting: false,
    aliases: [{ id: 'a1', alias: 'team-code', target: 'gpt-5' }],
    modelPools: [],
    recoveryAttempts: 0,
    models: ['gpt-5', 'gpt-5-mini'],
    aliasError: 'Clear aliases before disabling rewriting.',
    poolError: 'Clear pools before disabling rewriting.'
  });

  const toggle = disabledTarget.querySelector<HTMLInputElement>('#code-model-rewriting');
  const disabledAlerts = Array.from(disabledTarget.querySelectorAll<HTMLElement>('.field-error[role="alert"]'));
  expect(disabledAlerts).toHaveLength(2);
  expect(toggle?.getAttribute('aria-invalid')).toBe('true');
  expect(toggle?.getAttribute('aria-describedby')?.split(' ')).toEqual(disabledAlerts.map((el) => el.id));

  const { target: enabledTarget } = mountWithState(CodeRewritingFields, {
    modelRewriting: true,
    aliases: [{ id: 'a1', alias: '', target: '' }],
    modelPools: [{ id: 'p1', publicModel: 'gpt-5', targets: ['gpt-5', ''] }],
    recoveryAttempts: 1,
    models: ['gpt-5', 'gpt-5-mini'],
    aliasError: 'Enter an alias name.',
    poolError: 'Choose a fallback model.'
  });

  const [aliasAlert, poolAlert] = Array.from(enabledTarget.querySelectorAll<HTMLElement>('.field-error[role="alert"]'));
  expect(aliasAlert?.textContent).toBe('Enter an alias name.');
  expect(poolAlert?.textContent).toBe('Choose a fallback model.');

  const aliasInput = findControl(enabledTarget, 'Alias name', HTMLInputElement);
  const aliasSelect = findControl(enabledTarget, 'Target native model', HTMLSelectElement);
  expect(aliasInput?.getAttribute('aria-invalid')).toBe('true');
  expect(aliasInput?.getAttribute('aria-describedby')).toBe(aliasAlert?.id);
  expect(aliasSelect?.getAttribute('aria-invalid')).toBe('true');
  expect(aliasSelect?.getAttribute('aria-describedby')).toBe(aliasAlert?.id);

  const publicSelect = findControl(enabledTarget, 'Public model', HTMLSelectElement);
  const fallbackSelect = findControl(enabledTarget, 'Fallback 1 model', HTMLSelectElement);
  expect(publicSelect?.getAttribute('aria-invalid')).toBe('true');
  expect(publicSelect?.getAttribute('aria-describedby')).toBe(poolAlert?.id);
  expect(fallbackSelect?.getAttribute('aria-invalid')).toBe('true');
  expect(fallbackSelect?.getAttribute('aria-describedby')).toBe(poolAlert?.id);
});

it('announces CodePaidRoutingFields, CodeResearchFields, and CodePublicationOptIns errors as linked alerts', () => {
  const { target: paidTarget } = mountWithState(CodePaidRoutingFields, {
    paidParticipation: false,
    paidTargets: {},
    paidFallbackTargets: {},
    models: ['gpt-5'],
    providers: [],
    runners: [],
    error: 'Choose a paid target.'
  });
  const paidCheckbox = paidTarget.querySelector<HTMLInputElement>('#code-paid-participation');
  const paidAlert = paidTarget.querySelector<HTMLElement>('.field-error[role="alert"]');
  expect(paidAlert?.id).toBeTruthy();
  expect(paidAlert?.textContent).toBe('Choose a paid target.');
  expect(paidCheckbox?.getAttribute('aria-invalid')).toBe('true');
  expect(paidCheckbox?.getAttribute('aria-describedby')).toBe(paidAlert?.id);

  const { target: researchTarget } = mountWithState(CodeResearchFields, {
    research: true,
    researchAccount: '',
    researchServices: [],
    researchAccounts: [],
    services: [],
    error: 'Choose an enrolled Z.ai account.'
  });
  const researchCheckbox = researchTarget.querySelector<HTMLInputElement>('#code-research-enabled');
  const researchSelect = researchTarget.querySelector<HTMLSelectElement>('#code-research-account');
  const researchAlert = researchTarget.querySelector<HTMLElement>('.field-error[role="alert"]');
  expect(researchAlert?.id).toBeTruthy();
  expect(researchAlert?.textContent).toBe('Choose an enrolled Z.ai account.');
  expect(researchCheckbox?.getAttribute('aria-invalid')).toBe('true');
  expect(researchCheckbox?.getAttribute('aria-describedby')).toBe(researchAlert?.id);
  expect(researchSelect?.getAttribute('aria-invalid')).toBe('true');
  expect(researchSelect?.getAttribute('aria-describedby')).toBe(researchAlert?.id);

  const { target: optInsTarget } = mountWithState(CodePublicationOptIns, {
    translation: false,
    codexCLIIdentity: false,
    hasCodex: false,
    translationErrorId: 'route-translation-error'
  });
  const translationCheckbox = optInsTarget.querySelector<HTMLInputElement>('#code-translation');
  expect(translationCheckbox?.getAttribute('aria-invalid')).toBe('true');
  expect(translationCheckbox?.getAttribute('aria-describedby')).toBe('route-translation-error');
});
