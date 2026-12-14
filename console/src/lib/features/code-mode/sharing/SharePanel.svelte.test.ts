import { flushSync, getAllContexts, mount, unmount } from 'svelte';
import { expect, it, onTestFinished, vi } from 'vitest';
import { confirmAction } from '#lib/components/confirm.js';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountState, setFieldValue } from '#test/mount.js';
import CodeManagement from '../CodeManagement.svelte';
import { setCodeModeContext } from '../codeModeState.svelte.js';
import { codeAccount, codePool } from '../test/fixtures.js';
import type { Share } from './api.js';

vi.mock('#lib/components/confirm.js', () => ({ confirmAction: vi.fn() }));

const pool = codePool({ kind: 'shared', account_ids: [] });
const share: Share = {
  id: 'offer',
  project_id: pool.project_id,
  pool_id: pool.id,
  runner_id: 'paired',
  account_name: 'Laptop',
  billing: 'metered',
  provider: 'Provider',
  build_digest: 'a'.repeat(64),
  models: ['small'],
  offered_by: 'owner',
  offered_at: '2026-01-01T00:00:00Z',
  approved_at: null,
  approved_by: null,
  revoked_at: null
};

function accountsView(allowed: boolean) {
  const { target, value } = mountState(
    ({ target }) => {
      const ctx = {
        projectId: pool.project_id,
        projectName: 'Atlas',
        allowed,
        principal: 'owner',
        gatewayURL: '',
        setGatewayURL: vi.fn(),
        setDraftDirty: vi.fn(),
        openQuickSetup: vi.fn()
      };
      setCodeModeContext(ctx);
      return mount(CodeManagement, {
        target,
        context: getAllContexts(),
        props: {
          kind: 'accounts',
          projectId: ctx.projectId,
          allowed,
          gatewayURL: '',
          onGatewayURLChange: vi.fn(),
          onDraftChange: vi.fn()
        }
      });
    },
    { attach: true }
  );
  onTestFinished(() => unmount(value));
  return target;
}

function openSharing(target: HTMLElement) {
  const summary = [...target.querySelectorAll('summary')].find((item) =>
    item.textContent?.includes('Paired account sharing')
  );
  summary?.click();
  flushSync();
}

it('lets an owner with keys offer only selected models and withdraw without project approval authority', async () => {
  const offer = vi.fn<(request: Request) => { id: string }>(() => ({ id: share.id }));
  const withdraw = vi.fn(() => ({ id: share.id }));
  const list = vi.fn(() => ({ items: offer.mock.calls.length && !withdraw.mock.calls.length ? [share] : [] }));
  serve(
    routes({
      'GET /api/v1/code/plugin-shares': list,
      'POST /api/v1/code/plugin-shares': offer,
      'POST /api/v1/code/plugin-shares/offer/revoke': withdraw,
      'GET /api/v1/code/plugin-runners': {
        items: [
          {
            id: share.runner_id,
            project_id: pool.project_id,
            owner_id: share.offered_by,
            placement: 'paired',
            build_digest: share.build_digest,
            provider: share.provider
          }
        ]
      },
      'GET /api/v1/code/accounts': {
        items: [
          codeAccount({
            id: share.runner_id,
            credential_id: null,
            runner: {
              provider: share.provider,
              placement: 'paired',
              billing: share.billing,
              online: true,
              build_digest: share.build_digest
            },
            name: share.account_name,
            models: ['small', 'large']
          })
        ]
      },
      'GET /api/v1/code/pools': { items: [pool, codePool({ id: 'private', name: 'Private' })] }
    }),
    ['read', 'self', 'keys']
  );
  const target = accountsView(false);
  await eventually(() => expect(target.textContent).toContain(share.account_name));
  expect(target.textContent).toContain('Provider · Paired · Metered · Online');
  expect(list).not.toHaveBeenCalled();
  openSharing(target);
  await eventually(() => expect(findButton(target, 'Offer account')).toBeDefined());
  setFieldValue(findControl(target, 'Paired account', HTMLSelectElement), share.runner_id);
  const select = findControl(target, 'Shared pool', HTMLSelectElement);
  expect(select.textContent).not.toContain('Private');
  setFieldValue(select, pool.id);
  expect(target.textContent).toContain('computer owner can see all prompts');
  clickButton(target, 'Offer account');
  expect(target.textContent).toContain('Select at least one model');
  expect(offer).not.toHaveBeenCalled();
  findControl(target, 'small').click();
  clickButton(target, 'Offer account');
  await eventually(() => expect(findButton(target, 'Withdraw share')).toBeDefined());
  expect(await offer.mock.calls[0][0].json()).toEqual({
    runner_id: share.runner_id,
    pool_id: pool.id,
    models: ['small']
  });
  expect(findButton(target, 'Approve share')).toBeUndefined();
  vi.mocked(confirmAction).mockResolvedValue(true);
  clickButton(target, 'Withdraw share');
  await eventually(() => expect(findButton(target, 'Withdraw share')).toBeUndefined());
  expect(withdraw).toHaveBeenCalledOnce();
});

it('shows consent with an empty account list and refreshes the pool only after explicit approval', async () => {
  const approve = vi.fn(() => ({ id: share.id }));
  const pools = vi.fn(() => ({ items: [pool] }));
  serve(
    routes({
      'GET /api/v1/code/plugin-shares': () => ({
        items: [{ ...share, offered_by: 'developer', approved_at: approve.mock.calls.length ? share.offered_at : null }]
      }),
      'POST /api/v1/code/plugin-shares/offer/approve': approve,
      'GET /api/v1/code/pools': pools
    }),
    ['read', 'self', 'configure']
  );
  const target = accountsView(true);
  openSharing(target);
  await eventually(() => expect(findButton(target, 'Approve share')).toBeDefined());
  expect(target.textContent).toContain(share.build_digest);
  expect(target.textContent).toContain('Provider · Paired · Metered');
  expect(target.textContent).toContain('charges the account owner');
  vi.mocked(confirmAction).mockResolvedValueOnce(false).mockResolvedValueOnce(true);
  clickButton(target, 'Approve share');
  await Promise.resolve();
  expect(approve).not.toHaveBeenCalled();
  expect(pools).toHaveBeenCalledOnce();
  clickButton(target, 'Approve share');
  await eventually(() => expect(target.textContent).toContain('Republish existing routes'));
  expect(pools).toHaveBeenCalledTimes(2);
  expect(findButton(target, 'Withdraw share')).toBeDefined();
});
