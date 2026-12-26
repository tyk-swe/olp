import { expect, it, onTestFinished, vi } from 'vitest';
import { flushSync } from 'svelte';
import { ApiProblem } from '#lib/management/http.js';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import type { Build } from '#lib/domain/plugins/api.js';
import NetworkAccess from './NetworkAccess.svelte';
import PluginBrowser from '../PluginBrowser.svelte';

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
  return mountWithState(PluginBrowser, {}, { attach: true }).target;
}
function choose(target: ParentNode, label: string) {
  findControl(target, label).click();
  flushSync();
}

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
  expect(cancel.defaultPrevented).toBe(false);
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

it('announces NetworkAccess mode errors as alerts linked to the mode controls', async () => {
  const { target } = mountWithState(
    NetworkAccess,
    {
      submit: 'Save permissions',
      send: async () => {
        throw new ApiProblem({
          title: 'Validation failed',
          status: 422,
          errors: { egress_mode: [{ code: 'invalid', message: 'Choose a supported egress mode.' }] }
        });
      },
      onSaved: vi.fn(),
      refresh: async () => {},
      onCancel: vi.fn(),
      busy: false
    },
    { attach: true }
  );

  clickButton(target, 'Save permissions');

  await eventually(() => {
    const error = target.querySelector<HTMLElement>('.field-error[role="alert"]');
    expect(error?.textContent).toBe('Choose a supported egress mode.');
    expect(error?.id).toBeTruthy();

    const fieldset = target.querySelector<HTMLFieldSetElement>('fieldset');
    expect(fieldset?.getAttribute('aria-describedby')).toBe(error?.id);

    const radios = Array.from(target.querySelectorAll<HTMLInputElement>('input[type="radio"][name="mode"]'));
    expect(radios).toHaveLength(2);
    for (const radio of radios) {
      expect(radio.getAttribute('aria-describedby')).toBe(error?.id);
    }
  });
});
