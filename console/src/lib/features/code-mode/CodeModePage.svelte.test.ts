import { getAllContexts, mount, unmount, type ComponentProps } from 'svelte';
import { assert, expect, it, onTestFinished, vi } from 'vitest';
import { COLLECTION_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountState, mountWithState, setFieldValue } from '#test/mount.js';
import CodeManagement from './CodeManagement.svelte';
import CodeDiagnostics from '#lib/features/code-mode/diagnostics/CodeDiagnostics.svelte';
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
