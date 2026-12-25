import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import { codeRunner } from '../test/fixtures.js';
import UpgradeRunnerDialog from './UpgradeRunnerDialog.svelte';

const runner = codeRunner({
  id: 'runner-1',
  name: 'Managed Runner',
  package_name: 'pkg-runner',
  version: '1.0.0',
  provider: 'sample',
  build_id: 'build-1'
});

const builds = [
  {
    id: 'build-1',
    digest: 'a'.repeat(64),
    bundle_digest: 'b'.repeat(64),
    egress_mode: 'public_https',
    state: 'approved',
    approved_at: '2026-12-01T00:00:00Z',
    manifest: { name: 'pkg-runner', version: '1.0.0', providers: ['sample'] }
  },
  {
    id: 'build-2',
    digest: 'c'.repeat(64),
    bundle_digest: 'd'.repeat(64),
    egress_mode: 'public_https',
    state: 'approved',
    approved_at: '2026-12-10T00:00:00Z',
    manifest: { name: 'pkg-runner', version: '1.1.0', providers: ['sample'] }
  }
];

function optionsDetails(target: ParentNode) {
  const summary = [...target.querySelectorAll('summary')].find((el) => el.textContent?.trim() === 'Options');
  const details = summary?.closest('details');
  if (!details) throw new Error('Missing Options disclosure');
  return details;
}

describe('UpgradeRunnerDialog', () => {
  it('collapses Options by default and clears existing options via checkbox without typing {}', async () => {
    let sentBody: unknown;
    const refresh = vi.fn(async () => {});
    const onClose = vi.fn();

    serve(
      routes({
        'GET /api/v1/code/plugin-builds': { items: builds },
        'POST /api/v1/code/plugin-runners/runner-1/upgrade': async (request) => {
          sentBody = await request.json();
          return { republish_required: false, affected_routes: [] };
        }
      }),
      ['self', 'manage_plugins']
    );

    const { target } = mountWithState(UpgradeRunnerDialog, { runner, refresh, onClose }, { attach: true });
    await eventually(() => expect(target.querySelector('form')).not.toBeNull());

    const details = optionsDetails(target);
    expect(details.open).toBe(false);

    details.open = true;
    details.dispatchEvent(new Event('toggle'));
    flushSync();

    const clearCheckbox = findControl(target, 'Clear existing options');
    const optionsTextarea = findControl(target, 'Options JSON', HTMLTextAreaElement);
    expect(optionsTextarea.disabled).toBe(false);

    clearCheckbox.checked = true;
    clearCheckbox.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    expect(optionsTextarea.disabled).toBe(true);

    submitForm(target);
    await eventually(() => expect(sentBody).toEqual({ options: {} }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('auto-opens Options when validation or server returns an options field error', async () => {
    serve(
      routes({
        'GET /api/v1/code/plugin-builds': { items: builds },
        'POST /api/v1/code/plugin-runners/runner-1/upgrade': () =>
          json(
            {
              title: 'Invalid request',
              status: 422,
              errors: { options: [{ code: 'invalid', message: 'Unsupported runner option.' }] }
            },
            422
          )
      }),
      ['self', 'manage_plugins']
    );

    const { target } = mountWithState(
      UpgradeRunnerDialog,
      { runner, refresh: vi.fn(async () => {}), onClose: vi.fn() },
      { attach: true }
    );
    await eventually(() => expect(target.querySelector('form')).not.toBeNull());

    const details = optionsDetails(target);
    expect(details.open).toBe(false);

    setFieldValue(findControl(target, 'Approved build', HTMLSelectElement), 'build-2');
    submitForm(target);

    await eventually(() => expect(details.open).toBe(true));
    expect(target.textContent).toContain('Unsupported runner option.');
  });
});
