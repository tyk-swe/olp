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
  expect(target.querySelector('.suffix')).toBeNull();
  expect(input().closest('.form-field-control.has-unit')?.querySelector('.form-field-unit')?.textContent).toBe('days');
  expect(target.querySelectorAll('label')).toHaveLength(1);
  expect(input().getAttribute('aria-describedby')?.split(' ')).toEqual([
    'setting-retention.usage_days-help',
    'setting-retention.usage_days-unit'
  ]);
  expect(target.querySelector('#setting-retention\\.usage_days-unit')?.textContent).toBe('days');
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

it('validates and saves health default settings with units', async () => {
  const healthSetting = {
    key: 'health.failure_threshold',
    value: '5',
    etag: 'etag-h1',
    updated_at: '2026-01-01T00:00:00Z',
    updated_by: 'owner'
  };
  const writes = vi.fn<(body: { value: string }) => void>();
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/auth/capabilities') return json({ local_login_enabled: true, oidc_login_enabled: false });
      if (path === '/api/v1/branding') return json({ display_name: 'OLP', accent_color: '#2563eb' });
      if (request.method === 'PUT') {
        const body = (await request.json()) as { value: string };
        writes(body);
        return json({ ...healthSetting, value: body.value, etag: 'etag-h2' });
      }
      return json({ items: [healthSetting] });
    },
    ['read', 'settings']
  );
  const { target } = mountWithState(SettingsPage, { view: 'general' as const });
  const input = () => {
    const found = target.querySelector<HTMLInputElement>('#setting-health\\.failure_threshold');
    if (!found) throw new Error('Missing health.failure_threshold input');
    return found;
  };
  await eventually(() => expect(input().value).toBe('5'));
  expect(target.querySelector('.suffix')).toBeNull();
  expect(input().closest('.form-field-control.has-unit')?.querySelector('.form-field-unit')?.textContent).toBe(
    'failures'
  );
  expect(input().getAttribute('aria-describedby')?.split(' ')).toEqual([
    'setting-health.failure_threshold-help',
    'setting-health.failure_threshold-unit'
  ]);
  expect(target.querySelector('#setting-health\\.failure_threshold-unit')?.textContent).toBe('failures');

  // Out-of-range value shows inline validation error and does not call PUT.
  setFieldValue(input(), '1500');
  const form = input().closest('form');
  if (!form) throw new Error('Missing setting form');
  form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
  await eventually(() =>
    expect(target.querySelector('#setting-health\\.failure_threshold-error')?.textContent).toContain('1 to 1000')
  );
  expect(input().getAttribute('aria-describedby')?.split(' ')).toEqual([
    'setting-health.failure_threshold-error',
    'setting-health.failure_threshold-help',
    'setting-health.failure_threshold-unit'
  ]);
  expect(writes).not.toHaveBeenCalled();

  // Valid value saves cleanly.
  setFieldValue(input(), '12');
  form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
  await eventually(() => expect(writes).toHaveBeenCalledWith({ value: '12' }));
});

it('returns focus to the setting input on Cancel and async Save without stealing focus moved elsewhere', async () => {
  const secondSetting = {
    key: 'retention.requests_days',
    value: '14',
    etag: 'etag-r2',
    updated_at: '2026-01-01T00:00:00Z',
    updated_by: 'owner'
  };
  let releaseSave = Promise.withResolvers<void>();
  let saveStarted = Promise.withResolvers<void>();
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/auth/capabilities') return json({ local_login_enabled: true, oidc_login_enabled: false });
      if (request.method === 'PUT') {
        const body = (await request.json()) as { value: string };
        const key = path.split('/').pop()!;
        const base = key === setting.key ? setting : secondSetting;
        saveStarted.resolve();
        await releaseSave.promise;
        return json({ ...base, value: body.value, etag: `${base.etag}-next` });
      }
      return json({ items: [setting, secondSetting] });
    },
    ['read', 'settings']
  );
  onTestFinished(() => releaseSave.resolve());

  const { target } = mountWithState(SettingsPage, { view: 'retention' as const }, { attach: true });
  const firstInput = () => target.querySelector<HTMLInputElement>('#setting-retention\\.usage_days')!;
  const secondInput = () => target.querySelector<HTMLInputElement>('#setting-retention\\.requests_days')!;
  const findRowButton = (inputEl: HTMLInputElement, text: string) =>
    [...(inputEl.closest('form')?.querySelectorAll<HTMLButtonElement>('button') ?? [])].find(
      (btn) => btn.textContent?.trim() === text
    );

  await eventually(() => expect(firstInput()?.value).toBe('30'));

  // 1. Cancel returns focus to the setting input.
  setFieldValue(firstInput(), '45');
  const cancelBtn = findRowButton(firstInput(), 'Cancel')!;
  cancelBtn.focus();
  cancelBtn.click();
  await eventually(() => expect(findRowButton(firstInput(), 'Cancel')).toBeUndefined());
  await eventually(() => expect(document.activeElement).toBe(firstInput()));

  // 2. Async Save returns focus to the setting input when focus remains on Save.
  setFieldValue(firstInput(), '50');
  const saveBtn = findRowButton(firstInput(), 'Save')!;
  saveBtn.focus();
  saveBtn.click();
  await saveStarted.promise;
  releaseSave.resolve();
  await eventually(() => expect(findRowButton(firstInput(), 'Save')).toBeUndefined());
  await eventually(() => expect(document.activeElement).toBe(firstInput()));

  // 3. Async Save does NOT steal focus if user moved focus to another setting input before save finishes.
  saveStarted = Promise.withResolvers<void>();
  releaseSave = Promise.withResolvers<void>();
  setFieldValue(firstInput(), '55');
  const saveBtn2 = findRowButton(firstInput(), 'Save')!;
  saveBtn2.focus();
  saveBtn2.click();
  await saveStarted.promise;
  secondInput().focus();
  expect(document.activeElement).toBe(secondInput());
  releaseSave.resolve();
  await eventually(() => expect(findRowButton(firstInput(), 'Save')).toBeUndefined());
  expect(document.activeElement).toBe(secondInput());
});
