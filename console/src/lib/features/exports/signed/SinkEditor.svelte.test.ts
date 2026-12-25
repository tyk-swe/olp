import SinksPage from './SinksPage.svelte';
import { expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import type { ManagementOperation } from '#lib/management/requirements.js';
import { toasts } from '#lib/components/toasts.svelte.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton,
  findButton,
  findControl,
  mountWithState,
  reportedError,
  setFieldValue,
  submitForm
} from '#test/mount.js';
import type { Sink } from './api';
import { signedSink } from './test/fixtures';

it.each(['refresh', 'conflict'])('preserves export edits and offers reload after %s', async (trigger) => {
  const current = signedSink({ etag: 'before', name: 'Original', enabled: false });
  const load = vi.fn(() => json({ items: [current] }));
  const writes = vi.fn<(request: Request) => void>();
  serve(
    routes({
      'GET /api/v1/project-memberships': { items: [] },
      'GET /api/v1/sinks': () => load(),
      'PUT /api/v1/sinks/*': (request) => {
        writes(request);
        return problem(412, 'Changed elsewhere', 'https://openllmproxy.dev/problems/etag_mismatch');
      }
    }),
    ['read', 'settings']
  );
  const { target } = mountWithState(SinksPage);
  const button = (name: string) => findButton(target, name);
  const name = () => findControl(target, 'Name');
  await eventually(() => expect(button('Edit')).toBeDefined());
  clickButton(target, 'Edit');
  setFieldValue(name(), 'My draft');
  load.mockImplementation(() => json({ items: [{ ...current, name: 'Other operator', etag: 'remote' }] }));
  if (trigger === 'refresh') {
    clickButton(target, 'Refresh delivery counts');
    await eventually(() => expect(target.querySelector('tbody strong')?.textContent).toBe('Other operator'));
  }
  expect(name().value).toBe('My draft');
  submitForm(target);
  await eventually(() => expect(writes).toHaveBeenCalledOnce());
  expect(writes.mock.calls[0][0].headers.get('If-Match')).toBe('"before"');
  await eventually(() => expect(target.textContent).toContain('Changed elsewhere'));
  await eventually(() => expect(button('Reload')?.disabled).toBe(false));
  expect(name().value).toBe('My draft');
  clickButton(target, 'Reload');
  expect(name().value).toBe('Other operator');
});

const sink = signedSink();

function mountSinks(operations: ManagementOperation[], listed: Sink = sink) {
  serve(
    routes({ 'GET /api/v1/project-memberships': { items: [] }, 'GET /api/v1/sinks': { items: [listed] } }),
    operations
  );
  const { target } = mountWithState(SinksPage, {}, { attach: true });
  const button = (name: string) => findButton(target, name);
  return { target, button };
}

it('keeps an edited draft when the operator declines to discard it', async () => {
  const { target, button } = mountSinks(['read', 'settings']);
  await eventually(() => expect(button('Edit')).toBeDefined());
  clickButton(target, 'Edit');
  const name = () => findControl(target, 'Name');
  setFieldValue(name(), 'My draft');

  target.querySelector<HTMLButtonElement>('dialog [aria-label="Close"]')?.click();
  flushSync();

  expect(target.textContent).toContain('Discard unsaved changes?');
  const confirmDialog = target.querySelectorAll('dialog')[1];
  clickButton(confirmDialog, 'Cancel');
  flushSync();
  expect(name().value).toBe('My draft');
});

it('clears a new draft when the operator accepts discarding it', async () => {
  const { target, button } = mountSinks(['read', 'settings']);
  await eventually(() => expect(button('New export')).toBeDefined());
  clickButton(target, 'New export');
  const name = () => findControl(target, 'Name');
  setFieldValue(name(), 'Abandoned draft');

  target.querySelector<HTMLButtonElement>('dialog [aria-label="Close"]')?.click();
  flushSync();
  clickButton(target, 'Discard changes');
  flushSync();
  expect(target.querySelector('form')).toBeNull();
  clickButton(target, 'New export');

  expect(name().value).toBe('');
});

async function mountEditor(
  respond: (body: unknown) => Response | Promise<Response>,
  open: 'Edit' | 'New export' = 'Edit'
) {
  const writes = vi.fn<(body: unknown) => void>();
  const write = async (request: Request) => {
    const body: unknown = await request.json();
    writes(body);
    return respond(body);
  };
  serve(
    routes({
      'GET /api/v1/project-memberships': { items: [{ id: 'search', name: 'Search', role: 'manager' }] },
      'GET /api/v1/sinks': { items: [sink] },
      'POST /api/v1/sinks': write,
      'PUT /api/v1/sinks/*': write
    }),
    ['read', 'settings']
  );
  const { target } = mountWithState(SinksPage, {}, { attach: true });
  await eventually(() => clickButton(target, open));
  return { target, writes };
}

it('lets the operator remove audit events from a project export', async () => {
  const { target, writes } = await mountEditor(() => json(sink), 'New export');
  setFieldValue(findControl(target, 'Name'), 'Search facts');
  setFieldValue(findControl(target, 'HTTP or HTTPS destination'), 'https://export.example.test/search');
  const audit = findControl(target, 'audit');
  audit.click();
  await eventually(() => expect(target.querySelector('option[value="search"]')).not.toBeNull());
  const scope = target.querySelector('select') as HTMLSelectElement;
  setFieldValue(scope, 'search');
  submitForm(target);

  expect(reportedError(audit)).toBe('Audit events require an installation sink.');
  expect(audit.disabled).toBe(false);

  audit.click();
  flushSync();
  expect(audit.disabled).toBe(true);
  submitForm(target);

  await eventually(() => expect(writes).toHaveBeenCalledOnce());
  expect(writes.mock.calls[0][0]).toMatchObject({ project_id: 'search', streams: ['requests'] });
});

it('asks before Cancel discards an edited draft', async () => {
  const { target, button } = mountSinks(['read', 'settings']);
  await eventually(() => expect(button('Edit')).toBeDefined());
  clickButton(target, 'Edit');
  const name = () => findControl(target, 'Name');
  setFieldValue(name(), 'My draft');

  clickButton(target, 'Cancel');
  flushSync();
  expect(target.textContent).toContain('Discard unsaved changes?');
  const confirmDialog = target.querySelectorAll('dialog')[1];
  clickButton(confirmDialog, 'Cancel');
  flushSync();
  expect(name().value).toBe('My draft');

  clickButton(target, 'Cancel');
  flushSync();
  clickButton(target, 'Discard changes');
  await eventually(() => expect(target.querySelector('form')).toBeNull());
});

it('blocks Close and Escape while a signed export save is in flight and closes once it settles', async () => {
  const update = Promise.withResolvers<Response>();
  const listed = vi.fn(() => ({ items: [sink] }));
  serve(
    routes({
      'GET /api/v1/project-memberships': { items: [] },
      'GET /api/v1/sinks': () => listed(),
      'PUT /api/v1/sinks/*': () => update.promise
    }),
    ['read', 'settings']
  );
  const { target } = mountWithState(SinksPage, {}, { attach: true });
  await eventually(() => clickButton(target, 'Edit'));
  setFieldValue(findControl(target, 'Name'), 'Renamed facts');
  submitForm(target);
  await eventually(() => expect(findButton(target, 'Save export')?.getAttribute('aria-disabled')).toBe('true'));

  const dialog = target.querySelector('dialog')!;
  expect(dialog.getAttribute('aria-busy')).toBe('true');

  const closeButton = dialog.querySelector<HTMLButtonElement>('[aria-label="Close"]')!;
  expect(closeButton.disabled).toBe(true);
  closeButton.click();
  flushSync();
  expect(target.querySelectorAll('dialog')).toHaveLength(1);
  expect(dialog.open).toBe(true);

  const cancelEvent = new Event('cancel', { cancelable: true });
  dialog.dispatchEvent(cancelEvent);
  flushSync();
  expect(cancelEvent.defaultPrevented).toBe(true);
  expect(dialog.open).toBe(true);

  expect(['New export', 'Edit', 'Retire export'].map((name) => findButton(target, name)?.disabled)).toEqual([
    true,
    true,
    true
  ]);

  const renamed = { ...sink, name: 'Renamed facts' };
  listed.mockReturnValue({ items: [renamed] });
  update.resolve(json(renamed));

  await eventually(() => expect(target.querySelector('form')).toBeNull());
  await eventually(() => expect(toasts.items.map(({ message }) => message)).toEqual(['Saved Renamed facts']));
  expect(target.querySelector('tbody strong')?.textContent).toBe('Renamed facts');
  expect(findButton(target, 'Edit')?.disabled).toBe(false);
});

it.each(['New export', 'Edit'] as const)('locks the %s draft until the write settles', async (open) => {
  const pending = Promise.withResolvers<Response>();
  const respond = vi
    .fn<() => Response | Promise<Response>>()
    .mockReturnValueOnce(pending.promise)
    .mockReturnValue(json(sink));
  const { target, writes } = await mountEditor(respond, open);
  const name = findControl(target, 'Name');
  setFieldValue(name, 'Pending export');
  setFieldValue(findControl(target, 'HTTP or HTTPS destination'), 'https://export.example.test/new');
  submitForm(target);
  await eventually(() => expect(writes).toHaveBeenCalledOnce());
  expect(target.querySelectorAll('form input:enabled, form select:enabled')).toHaveLength(0);
  pending.resolve(problem(422, 'Please revise the export'));
  await eventually(() => expect(name.matches(':disabled')).toBe(false));
  expect(name.value).toBe('Pending export');
  setFieldValue(name, 'Revised export');
  submitForm(target);
  await eventually(() => expect(target.querySelector('form')).toBeNull());
  expect(writes.mock.calls[1][0]).toMatchObject({ name: 'Revised export' });
});

it('sends a synchronous test for a signed usage sink and displays the result', async () => {
  const tested = vi
    .fn<(path: string) => Response>()
    .mockReturnValueOnce(json({ status: 'delivered', duration_ms: 27 }));
  serve(
    routes({
      'GET /api/v1/project-memberships': { items: [] },
      'GET /api/v1/sinks': { items: [sink] },
      'POST /api/v1/sinks/*/test': (request) => tested(new URL(request.url).pathname)
    }),
    ['read', 'settings']
  );
  const { target } = mountWithState(SinksPage, {}, { attach: true });
  await eventually(() => expect(findButton(target, 'Send test')).toBeDefined());
  clickButton(target, 'Send test');
  await eventually(() => expect(target.textContent).toContain('27 ms'));
  expect(target.textContent).toContain('The destination accepted the synthetic test event.');
  expect(tested).toHaveBeenCalledExactlyOnceWith(`/api/v1/sinks/${sink.id}/test`);
});
