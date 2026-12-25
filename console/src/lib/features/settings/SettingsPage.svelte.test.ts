import { expect, it, onTestFinished, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import SettingsPage from './SettingsPage.svelte';

const setting = {
  key: 'retention.usage_days',
  value: '30',
  etag: 'etag-1',
  updated_at: '2026-01-01T00:00:00Z',
  updated_by: 'owner'
};

it('rebases a draft edited during a save onto the returned etag', async () => {
  const pending = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const writes = vi.fn<(request: Request, body: { value: string }) => void>();
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/auth/capabilities') return json({ local_login_enabled: true, oidc_login_enabled: false });
      if (request.method === 'PUT') {
        const body = (await request.json()) as { value: string };
        writes(request, body);
        if (writes.mock.calls.length === 1) {
          pending.resolve();
          await release.promise;
          return json({ ...setting, value: body.value, etag: 'etag-2' });
        }
        return json({ ...setting, value: body.value, etag: 'etag-3' });
      }
      return json({ items: [setting] });
    },
    ['read', 'settings']
  );
  onTestFinished(() => release.resolve());
  const { target } = mountWithState(SettingsPage, { view: 'retention' as const });
  const input = () => {
    const found = target.querySelector('input');
    if (!found) throw new Error('Missing setting input');
    return found;
  };
  const edit = (value: string) => setFieldValue(input(), value);
  const save = () => submitForm(target);
  const saveButton = () =>
    [...target.querySelectorAll('button')].find((item) => ['Save', 'Saving…'].includes(item.textContent?.trim() ?? ''));
  await eventually(() => expect(input().value).toBe('30'));
  edit('45');
  save();
  await pending.promise;
  edit('60');
  release.resolve();
  await eventually(() => expect(saveButton()?.getAttribute('aria-busy')).toBeNull());
  expect(input().value).toBe('60');
  save();
  await eventually(() => expect(writes).toHaveBeenCalledTimes(2));
  const [request, body] = writes.mock.calls[1];
  expect(request.headers.get('If-Match')).toBe('"etag-2"');
  expect(body.value).toBe('60');
  await eventually(() => expect(saveButton()).toBeUndefined());
});

it('validates and saves health default settings in general view', async () => {
  const healthSettings = [
    {
      key: 'health.failure_threshold',
      value: '5',
      etag: 'etag-ft-1',
      updated_at: '2026-01-01T00:00:00Z',
      updated_by: 'owner'
    },
    {
      key: 'health.circuit_open_seconds',
      value: '30',
      etag: 'etag-co-1',
      updated_at: '2026-01-01T00:00:00Z',
      updated_by: 'owner'
    }
  ];
  const writes = vi.fn<(path: string, body: { value: string }) => void>();
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/auth/capabilities') return json({ local_login_enabled: true, oidc_login_enabled: false });
      if (path === '/api/v1/branding') return json({ display_name: 'OLP', accent_color: null, logo_url: null });
      if (request.method === 'PUT') {
        const body = (await request.json()) as { value: string };
        writes(path, body);
        const key = path.split('/').at(-1) ?? '';
        const existing = healthSettings.find((item) => item.key === key) ?? healthSettings[0];
        return json({ ...existing, value: body.value, etag: `${existing.etag}-saved` });
      }
      return json({ items: healthSettings });
    },
    ['read', 'settings']
  );

  const { target } = mountWithState(SettingsPage, { view: 'general' as const });
  const thresholdInput = () => target.querySelector<HTMLInputElement>('#setting-health\\.failure_threshold');
  await eventually(() => expect(thresholdInput()?.value).toBe('5'));
  expect(target.textContent).toContain('Default circuit failure threshold');
  expect(target.textContent).toContain('failures');
  expect(target.textContent).toContain('seconds');

  const form = thresholdInput()?.closest('form');
  if (!form || !thresholdInput()) throw new Error('Missing health threshold form');

  setFieldValue(thresholdInput()!, '0');
  form.dispatchEvent(new SubmitEvent('submit', { bubbles: true, cancelable: true }));
  await eventually(() => expect(target.textContent).toContain('Use an integer from 1 to 1000.'));
  expect(writes).not.toHaveBeenCalled();

  setFieldValue(thresholdInput()!, '12');
  form.dispatchEvent(new SubmitEvent('submit', { bubbles: true, cancelable: true }));
  await eventually(() =>
    expect(writes).toHaveBeenCalledWith('/api/v1/settings/health.failure_threshold', { value: '12' })
  );
});
