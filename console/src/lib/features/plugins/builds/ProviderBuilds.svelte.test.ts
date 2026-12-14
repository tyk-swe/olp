import { expect, it, onTestFinished, vi } from 'vitest';
import { flushSync } from 'svelte';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import { confirmAction } from '#lib/components/confirm.js';
import type { Build } from './api.js';
import ProviderBuilds from './ProviderBuilds.svelte';

vi.mock('#lib/components/confirm.js', () => ({ confirmAction: vi.fn() }));

async function openBuilds(registry: () => { packages: string[] } | Response) {
  serve(routes({ 'GET /api/v1/code/plugin-registry': registry }), ['manage_plugins']);
  const { target } = mountWithState(ProviderBuilds, {}, { attach: true });
  clickButton(target, 'Manage provider builds');
  await eventually(() => expect(target.textContent).toContain('No provider builds yet'));
  return target;
}

it('loads packages on demand and copies only the selected community source', async () => {
  const registry = vi.fn(() => ({ packages: ['@sample/provider-cloud', 'local-provider'] }));
  const writeText = vi.fn(() => Promise.resolve());
  const target = await openBuilds(registry);
  expect(registry).not.toHaveBeenCalled();

  clickButton(target, 'Browse community providers');
  await eventually(() => expect(target.textContent).toContain('local-provider'));
  setFieldValue(findControl(target, 'Search by package or provider'), 'CLOUD');
  expect(target.textContent).not.toContain('local-provider');
  findControl(target, '@sample/provider-cloud').click();
  flushSync();

  vi.stubGlobal('navigator', { clipboard: { writeText } });
  onTestFinished(() => {
    vi.unstubAllGlobals();
  });
  const command = 'olp-runner stage --source community:@sample/provider-cloud --dir DIR';
  findButton(target, 'Copy')?.click();
  expect(writeText).toHaveBeenCalledWith(command);
});

it('keeps the manifest editable when the community registry is unavailable', async () => {
  const target = await openBuilds(() => problem(503, 'Offline'));
  const manifest = () => findControl(target, 'Staged manifest JSON', HTMLTextAreaElement);
  setFieldValue(manifest(), 'draft');
  clickButton(target, 'Browse community providers');
  await eventually(() => expect(target.textContent).toContain('community registry is unavailable'));
  expect(manifest().value).toBe('draft');
  expect(manifest().matches(':disabled')).toBe(false);
});

it('reviews grants before approval and removes the revoke action after confirmation', async () => {
  const build: Build = {
    id: 'build',
    digest: 'f'.repeat(64),
    approved_at: '2026-01-01T00:00:00Z',
    approved_by: 'owner',
    revoked_at: null,
    manifest: {
      name: 'fixture',
      version: '2',
      source: 'npm:fixture@2',
      pi: false,
      package_digest: 'a'.repeat(64),
      runtime_digest: 'b'.repeat(64),
      providers: ['sample'],
      permissions: { origins: ['https://example.test'], files: [], executables: [] }
    }
  };
  const approve = vi.fn<(request: Request) => Build>(() => build);
  const revoke = vi.fn(() => ({ id: build.id }));
  serve(
    routes({
      'GET /api/v1/code/plugin-builds': () => ({
        items: approve.mock.calls.length
          ? [{ ...build, revoked_at: revoke.mock.calls.length ? build.approved_at : null }]
          : []
      }),
      'POST /api/v1/code/plugin-builds': approve,
      'POST /api/v1/code/plugin-builds/build/revoke': revoke
    }),
    ['manage_plugins']
  );
  const { target } = mountWithState(ProviderBuilds, {}, { attach: true });
  clickButton(target, 'Manage provider builds');
  const manifest = await eventually(() => findControl(target, 'Staged manifest JSON', HTMLTextAreaElement));
  setFieldValue(manifest, JSON.stringify(build.manifest));
  clickButton(target, 'Review build');
  expect(target.textContent).toContain(build.manifest.permissions.origins[0]);
  expect(approve).not.toHaveBeenCalled();
  clickButton(target, 'Approve build');
  await eventually(() => expect(target.textContent).toContain('fixture 2 · Approved'));
  expect(await approve.mock.calls[0][0].json()).toEqual(build.manifest);
  [...target.querySelectorAll('summary')].find((item) => item.textContent?.includes('fixture 2'))?.click();
  vi.mocked(confirmAction).mockResolvedValueOnce(false).mockResolvedValueOnce(true);
  clickButton(target, 'Revoke build');
  await Promise.resolve();
  expect(revoke).not.toHaveBeenCalled();
  clickButton(target, 'Revoke build');
  await eventually(() => expect(target.textContent).toContain('fixture 2 · Revoked'));
  expect(findButton(target, 'Revoke build')).toBeUndefined();
});
