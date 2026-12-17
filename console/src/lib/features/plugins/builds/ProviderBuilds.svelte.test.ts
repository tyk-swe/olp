import { expect, it, onTestFinished, vi } from 'vitest';
import { flushSync } from 'svelte';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import { confirmAction } from '#lib/components/confirm.js';
import type { Build } from '#lib/domain/plugins/api.js';
import PluginBrowser from '../PluginBrowser.svelte';
import PluginsPage from '../PluginsPage.svelte';

vi.mock('#lib/components/confirm.js', () => ({ confirmAction: vi.fn() }));

const build: Build = {
  id: 'build',
  bundle_digest: null,
  etag: 'original',
  egress_mode: 'allowlist',
  allowed_origins: ['https://example.test'],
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

const container: Build = { ...build, bundle_digest: 'c'.repeat(64) };
const item = {
  package: '@sample/provider-cloud',
  name: 'Cloud',
  description: 'Use hosted inference',
  source: 'community:@sample/provider-cloud',
  providers: ['exported-cloud'],
  auth_types: ['oauth'],
  suggested_origins: ['https://cloud.test']
};
const registry = { packages: [item.package], items: [item] };
const runtime = { driver: 'docker', healthy: true, enabled: true, idle_timeout_seconds: 600, max_bundle_bytes: 1024 };

function openPage(overrides: Parameters<typeof routes>[0] = {}) {
  serve(
    routes({
      'GET /api/v1/code/plugin-runtime': runtime,
      'GET /api/v1/code/plugin-builds': { items: [container] },
      'GET /api/v1/code/plugin-registry': registry,
      'GET /api/v1/plugin-index': {
        key_id: 'signer',
        published_at: build.approved_at,
        items: [{ name: 'WASM sample', description: 'Inspect requests', releases: [] }]
      },
      ...overrides
    }),
    ['manage_plugins', 'read']
  );
  return mountWithState(PluginsPage, {}, { attach: true }).target;
}
function choose(target: ParentNode, label: string) {
  findControl(target, label).click();
  flushSync();
}

it('searches the signed index and community metadata together and offers CLI staging without a runtime', async () => {
  const load = vi.fn(() => registry);
  const target = openPage({
    'GET /api/v1/code/plugin-runtime': { ...runtime, driver: 'none', enabled: false },
    'GET /api/v1/code/plugin-registry': load
  });
  await eventually(() => expect(target.textContent).toContain('CLI only'));
  expect(load).not.toHaveBeenCalled();
  choose(target, 'Discover');
  await eventually(() => expect(target.textContent).toContain(item.description));
  expect(target.textContent).toContain('WASM sample');
  expect(target.textContent).toContain('signer');
  expect(target.textContent).toContain(item.suggested_origins[0]);
  expect(target.textContent).toContain('olp-runner stage --source community:@sample/provider-cloud --dir DIR');
  expect(findButton(target, 'Install')).toBeUndefined();
  setFieldValue(findControl(target, 'Search catalog'), 'OAUTH');
  expect(target.textContent).toContain(item.package);
  expect(target.textContent).not.toContain('WASM sample');
  setFieldValue(findControl(target, 'Search catalog'), 'inspect');
  expect(target.textContent).toContain('WASM sample');
  expect(target.textContent).not.toContain(item.package);
});
it('keeps the manifest editable when the community registry is unavailable', async () => {
  const target = openPage({ 'GET /api/v1/code/plugin-registry': problem(503, 'Offline') });
  choose(target, 'Discover');
  clickButton(target, 'Custom +');
  await eventually(() => findControl(target, 'Staged manifest JSON', HTMLTextAreaElement));
  const manifest = () => findControl(target, 'Staged manifest JSON', HTMLTextAreaElement);
  setFieldValue(manifest(), 'draft');

  await eventually(() => expect(target.textContent).toContain('community registry is unavailable'));
  expect(manifest().value).toBe('draft');
  expect(manifest().matches(':disabled')).toBe(false);
});

it('reviews grants before approval and removes the revoke action after confirmation', async () => {
  const approve = vi.fn<(request: Request) => Build>(() => build);
  const revoke = vi.fn(() => ({ id: build.id }));
  const target = openPage({
    'GET /api/v1/code/plugin-builds': () => ({
      items: approve.mock.calls.length
        ? [{ ...build, revoked_at: revoke.mock.calls.length ? build.approved_at : null }]
        : []
    }),
    'POST /api/v1/code/plugin-builds': approve,
    'POST /api/v1/code/plugin-builds/build/revoke': revoke
  });
  choose(target, 'Discover');
  clickButton(target, 'Custom +');
  const manifest = await eventually(() => findControl(target, 'Staged manifest JSON', HTMLTextAreaElement));
  setFieldValue(manifest, JSON.stringify(build.manifest));
  clickButton(target, 'Review build');
  expect(target.textContent).toContain(build.manifest.permissions.origins[0]);
  expect(approve).not.toHaveBeenCalled();
  clickButton(target, 'Approve build');
  await eventually(() => expect(approve).toHaveBeenCalled());

  await eventually(() => expect(target.textContent).toContain('CLI build'));
  expect(await approve.mock.calls[0][0].json()).toEqual(build.manifest);

  vi.mocked(confirmAction).mockResolvedValueOnce(false).mockResolvedValueOnce(true);
  clickButton(target, 'Revoke');
  await Promise.resolve();
  expect(revoke).not.toHaveBeenCalled();
  clickButton(target, 'Revoke');
  await eventually(() => expect(target.textContent).toContain('No plugins installed'));
  expect(findButton(target, 'Revoke')).toBeUndefined();
});

it.each(['allowlist', 'public_https'])('polls the community stage and approves reviewed %s access', async (mode) => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  onTestFinished(() => {
    vi.useRealTimers();
  });
  const stage = vi.fn<(request: Request) => { id: string }>(() => ({ id: 'job' }));
  const approved = { ...container, id: 'second', community_package: item.package };
  const approve = vi.fn<(request: Request) => Build>(() => approved);
  const poll = vi
    .fn()
    .mockReturnValueOnce({ status: 'staging', source: item.source, logs: 'Preparing package' })
    .mockReturnValue({
      status: 'ready',
      source: item.source,
      logs: 'Finished',
      manifest: { ...build.manifest, version: '3', providers: ['new-export'] },
      bundle_digest: container.bundle_digest,
      suggested_origins: [
        { origin: 'https://cloud.test', confidence: 'high', reason: 'Provider API' },
        { origin: 'https://extra.test', confidence: 'low', reason: 'Found in source' }
      ]
    });
  const target = openPage({
    'GET /api/v1/code/plugin-builds': () => ({
      items: approve.mock.calls.length ? [approved, container] : [container]
    }),
    'POST /api/v1/code/plugin-stage-jobs': stage,
    'GET /api/v1/code/plugin-stage-jobs/job': poll,
    'POST /api/v1/code/plugin-stage-jobs/job/approve': approve
  });
  choose(target, 'Discover');
  await eventually(() => expect(findButton(target, 'Install')).toBeDefined());
  const search = findControl(target, 'Search catalog');
  setFieldValue(search, item.providers[0]);
  const install = findButton(target, 'Install');
  install?.click();
  install?.click();
  await eventually(() => expect(target.textContent).toContain('Preparing package'));
  const cancel = new Event('cancel', { cancelable: true });
  target.querySelector('dialog')?.dispatchEvent(cancel);
  expect(cancel.defaultPrevented).toBe(true);
  expect(stage).toHaveBeenCalledOnce();
  expect(await stage.mock.calls[0][0].json()).toEqual({ source: item.source, include_pi: false });
  await vi.advanceTimersByTimeAsync(1000);
  await eventually(() => expect(findButton(target, 'Approve installation')?.disabled).toBe(false));
  expect(target.textContent).toContain('Previous approval');
  expect(target.textContent).toContain('new-export');
  expect(target.textContent).toContain('Found in source');
  expect(target.querySelector<HTMLInputElement>('input[value="https://cloud.test"]')?.checked).toBe(true);
  expect(target.querySelector<HTMLInputElement>('input[value="https://extra.test"]')?.checked).toBe(false);
  expect(approve).not.toHaveBeenCalled();
  if (mode === 'public_https') {
    choose(target, 'Allow public HTTPS');
    expect(target.textContent).toContain('loopback');
  } else {
    clickButton(target, 'Add origin');
    setFieldValue(findControl(target, 'Custom origin 1'), 'https://custom.test');
  }
  clickButton(target, 'Approve installation');
  await eventually(() => expect(approve).toHaveBeenCalledOnce());
  expect(await approve.mock.calls[0][0].json()).toEqual({
    egress_mode: mode,
    allowed_origins: mode === 'allowlist' ? ['https://cloud.test', 'https://custom.test'] : []
  });
  await eventually(() => expect(target.querySelector('dialog')).toBeNull());
  expect(findControl(target, 'Search catalog').value).toBe(item.providers[0]);
  expect(findButton(target, 'Install')).toBeUndefined();
  expect(target.querySelector('a')?.getAttribute('href')).toContain('code-mode/accounts?panel=runners&build=second');
});

it('edits container origins against the reviewed ETag and refreshes the origin count', async () => {
  const patch = vi.fn<(request: Request) => Build>(() => ({ ...container, allowed_origins: [] }));
  const target = openPage({
    'GET /api/v1/code/plugin-builds': () => ({
      items: [patch.mock.calls.length ? { ...container, allowed_origins: [] } : container]
    }),
    'PATCH /api/v1/code/plugin-builds/build/permissions': patch
  });
  await eventually(() => expect(target.textContent).toContain('Strict allowlist · 1 origin'));
  clickButton(target, 'Permissions');
  expect(findControl(target, 'Custom origin 1').value).toBe(container.allowed_origins[0]);
  clickButton(target, 'Remove');
  clickButton(target, 'Save permissions');
  await eventually(() => expect(target.textContent).toContain('Strict allowlist · 0 origins'));
  const request = patch.mock.calls[0][0];
  expect(request.headers.get('If-Match')).toBe('"original"');
  expect(await request.json()).toEqual({ egress_mode: 'allowlist', allowed_origins: [] });
  expect(target.querySelector('dialog')).toBeNull();
});

it('keeps a stale permissions draft visible and prevents overwriting the newer build', async () => {
  const patch = vi.fn(() => problem(412, 'Build changed', 'https://openllmproxy.dev/problems/etag_mismatch'));
  const target = openPage({
    'GET /api/v1/code/plugin-builds': () => ({
      items: [
        patch.mock.calls.length
          ? { ...container, etag: 'changed', allowed_origins: ['https://changed.test'] }
          : container
      ]
    }),
    'PATCH /api/v1/code/plugin-builds/build/permissions': patch
  });
  await eventually(() => expect(findButton(target, 'Permissions')).toBeDefined());
  clickButton(target, 'Permissions');
  setFieldValue(findControl(target, 'Custom origin 1'), 'https://draft.test');
  clickButton(target, 'Save permissions');
  await eventually(() => expect(target.textContent).toContain('Permissions changed'));
  expect(findControl(target, 'Custom origin 1').value).toBe('https://draft.test');
  expect(findButton(target, 'Save permissions')?.disabled).toBe(true);
  clickButton(target, 'Cancel');
  await eventually(() => expect(target.querySelector('dialog')).toBeNull());
  clickButton(target, 'Permissions');
  expect(findControl(target, 'Custom origin 1').value).toBe('https://changed.test');
});

it('upgrades a local pi build with uploaded bytes and shows failed staging logs without approval', async () => {
  const stage = vi.fn<(request: Request) => { id: string }>(() => ({ id: 'upload' }));
  const target = openPage({
    'GET /api/v1/code/plugin-builds': {
      items: [{ ...container, manifest: { ...container.manifest, source: 'local', pi: true } }]
    },
    'POST /api/v1/code/plugin-stage-jobs': stage,
    'GET /api/v1/code/plugin-stage-jobs/upload': {
      status: 'failed',
      source: 'upload',
      logs: 'No exports detected',
      error_detail: 'Missing providers'
    }
  });
  await eventually(() => expect(findButton(target, 'Upgrade')).toBeDefined());
  clickButton(target, 'Upgrade');
  const input = findControl(target, 'Provider file');
  Object.defineProperty(input, 'files', { value: [new File([new Uint8Array([0, 255, 7])], 'plugin.tgz')] });
  input.dispatchEvent(new Event('change', { bubbles: true }));
  flushSync();
  clickButton(target, 'Start staging');
  await eventually(() => expect(target.textContent).toContain('Missing providers'));
  expect(await stage.mock.calls[0][0].json()).toEqual({ include_pi: true, filename: 'plugin.tgz', archive: 'AP8H' });
  expect(target.querySelector('dialog details')?.textContent).toContain('No exports detected');
  expect(findButton(target, 'Approve build')).toBeUndefined();
});

it('filters installed WASM and active provider builds by kind and exported provider', async () => {
  const target = openPage({
    'GET /api/v1/plugins': {
      items: [
        {
          digest: 'a'.repeat(64),
          manifest: { name: 'Guard', version: '1', origins: [] },
          installed_at: build.approved_at
        }
      ]
    },
    'GET /api/v1/code/plugin-builds': {
      items: [
        container,
        { ...build, id: 'old', revoked_at: build.approved_at, manifest: { ...build.manifest, name: 'retired' } }
      ]
    }
  });
  await eventually(() => expect(target.textContent).toContain('Guard 1'));
  expect(target.textContent).toContain('fixture 2');
  expect(target.textContent).not.toContain('retired');
  const kind = findControl(target, 'Kind', HTMLSelectElement);
  setFieldValue(kind, 'wasm');
  expect(target.textContent).toContain('Guard 1');
  expect(target.textContent).not.toContain('fixture 2');
  setFieldValue(kind, 'all');
  setFieldValue(findControl(target, 'Search installed plugins'), 'SAMPLE');
  expect(target.textContent).toContain('fixture 2');
  expect(target.textContent).not.toContain('Guard 1');
});

it('retries a failed embedded install and hands off only the explicitly selected build', async () => {
  const wasm = vi.fn(() => ({ items: [] }));
  const onAddAccount = vi.fn();
  const installed = { ...container, community_package: item.package };
  const approve = vi.fn(() => installed);
  const stage = vi.fn().mockReturnValueOnce({ id: 'first' }).mockReturnValue({ id: 'retry' });
  serve(
    routes({
      'GET /api/v1/plugins': wasm,
      'GET /api/v1/plugin-index': wasm,
      'GET /api/v1/code/plugin-runtime': runtime,
      'GET /api/v1/code/plugin-builds': () => ({
        items: approve.mock.calls.length
          ? [installed]
          : [{ ...container, manifest: { ...container.manifest, name: item.package } }]
      }),
      'GET /api/v1/code/plugin-registry': registry,
      'POST /api/v1/code/plugin-stage-jobs': stage,
      'GET /api/v1/code/plugin-stage-jobs/first': { status: 'failed', error_detail: 'Unable to download package' },
      'GET /api/v1/code/plugin-stage-jobs/retry': {
        status: 'ready',
        manifest: installed.manifest,
        suggested_origins: []
      },
      'POST /api/v1/code/plugin-stage-jobs/retry/approve': approve
    }),
    ['manage_plugins', 'read']
  );
  const { target } = mountWithState(PluginBrowser, { onAddAccount }, { attach: true });
  choose(target, 'Discover');
  await eventually(() => expect(findButton(target, 'Install')).toBeDefined());
  clickButton(target, 'Install');
  await eventually(() => expect(target.textContent).toContain('Unable to download package'));
  clickButton(target, 'Retry');
  await eventually(() => expect(findButton(target, 'Approve installation')?.disabled).toBe(false));
  clickButton(target, 'Approve installation');
  await eventually(() => expect(findButton(target, 'Add account')).toBeDefined());
  expect(wasm).not.toHaveBeenCalled();
  expect(onAddAccount).not.toHaveBeenCalled();
  clickButton(target, 'Add account');
  expect(onAddAccount).toHaveBeenCalledWith(installed);
  expect(stage).toHaveBeenCalledTimes(2);
});

it('recognizes active community installs on load and offers staging again for revoked packages after runtime recovery', async () => {
  const check = vi
    .fn()
    .mockReturnValueOnce({ ...runtime, healthy: false })
    .mockReturnValue(runtime);
  const other = { ...item, package: 'other', source: 'community:other', name: 'Other provider' };
  const target = openPage({
    'GET /api/v1/code/plugin-runtime': check,
    'GET /api/v1/code/plugin-registry': { packages: [item.package, other.package], items: [item, other] },
    'GET /api/v1/code/plugin-builds': {
      items: [
        { ...container, community_package: item.package },
        { ...container, id: 'revoked', community_package: other.package, revoked_at: container.approved_at }
      ]
    }
  });
  choose(target, 'Discover');
  await eventually(() => expect(target.textContent).toContain('Check the Docker runtime'));
  expect(findButton(target, 'Install')).toBeUndefined();
  clickButton(target, 'Retry');
  await eventually(() => expect(findButton(target, 'Install')).toBeDefined());
  expect(findButton(target, 'Install')?.closest('article')?.textContent).toContain(other.name);
  setFieldValue(findControl(target, 'Search catalog'), item.package);
  expect(findButton(target, 'Install')).toBeUndefined();
  expect(target.textContent).toContain(`Installed ${container.manifest.version}`);
  expect(target.querySelector('a')?.getAttribute('href')).toContain('panel=runners&build=build');
});
