import { expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import ProviderBuilds from './ProviderBuilds.svelte';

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
  const command = 'olp-runner stage --source community:@sample/provider-cloud --dir DIR';
  target.querySelector<HTMLButtonElement>(`button[aria-label="Copy ${command}"]`)?.click();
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
