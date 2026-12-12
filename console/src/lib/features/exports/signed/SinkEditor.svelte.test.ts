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

it('preserves the signing credential when editing other fields and supports explicit removal', async () => {
  const writes = vi.fn<(body: unknown, etag: string | null) => void>();
  const current = signedSink({ etag: 'observed-version', enabled: false, has_credential: true });
  const listed = vi.fn(() => ({ items: [current] }));
  serve(
    routes({
      'GET /api/v1/project-memberships': { items: [] },
      'GET /api/v1/sinks': () => listed(),
      'PUT /api/v1/sinks/*': async (request) => {
        writes(await request.json(), request.headers.get('If-Match'));
        listed.mockReturnValue({ items: [{ ...current, etag: 'saved-version' }] });
        return { ...current, etag: 'saved-version' };
      }
    }),
    ['read', 'settings']
  );
  const { target } = mountWithState(SinksPage, {}, { attach: true });
  await eventually(() => clickButton(target, 'Edit'));
  setFieldValue(findControl(target, 'Name'), 'Renamed facts');
  submitForm(target);
  await eventually(() => expect(findButton(target, 'Edit')?.disabled).toBe(false));
  expect(target.querySelector('form')).toBeNull();
  expect(writes.mock.calls[0][0]).toMatchObject({ name: 'Renamed facts' });
  expect(writes.mock.calls[0][0]).not.toHaveProperty('credential');
  expect(writes.mock.calls[0][1]).toBe('"observed-version"');

  clickButton(target, 'Edit');
  const remove = findControl(target, 'Remove signing credential');
  remove.checked = true;
  remove.dispatchEvent(new Event('change', { bubbles: true }));
  flushSync();
  submitForm(target);
  await eventually(() => expect(writes).toHaveBeenCalledTimes(2));
  expect(writes.mock.calls[1][0]).toHaveProperty('credential', null);
  expect(writes.mock.calls[1][1]).toBe('"saved-version"');
});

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

it('offers no create or edit controls to a member who cannot write exports', async () => {
  const { target, button } = mountSinks(['read']);
  await eventually(() => expect(target.querySelector('tbody strong')?.textContent).toBe('Signed facts'));

  expect(button('New export')).toBeUndefined();
  expect(button('Edit')).toBeUndefined();
  expect(target.querySelector('form')).toBeNull();
});

it('keeps an edited draft when the operator declines to discard it', async () => {
  const decline = vi.fn(() => false);
  vi.stubGlobal('confirm', decline);
  const { target, button } = mountSinks(['read', 'settings']);
  await eventually(() => expect(button('Edit')).toBeDefined());
  clickButton(target, 'Edit');
  const name = () => findControl(target, 'Name');
  setFieldValue(name(), 'My draft');

  target.querySelector<HTMLButtonElement>('dialog [aria-label="Close"]')?.click();
  flushSync();

  expect(decline).toHaveBeenCalledOnce();
  expect(name().value).toBe('My draft');
});

it('clears a new draft when the operator accepts discarding it', async () => {
  vi.stubGlobal(
    'confirm',
    vi.fn(() => true)
  );
  const { target, button } = mountSinks(['read', 'settings']);
  await eventually(() => expect(button('New export')).toBeDefined());
  clickButton(target, 'New export');
  const name = () => findControl(target, 'Name');
  setFieldValue(name(), 'Abandoned draft');

  target.querySelector<HTMLButtonElement>('dialog [aria-label="Close"]')?.click();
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

it('reports a rejected draft on its inputs without writing, then saves the corrected one', async () => {
  const { target, writes } = await mountEditor(() => json(sink));
  const name = findControl(target, 'Name');
  const destination = findControl(target, 'HTTPS destination');
  const requests = findControl(target, 'requests');
  setFieldValue(name, '   ');
  setFieldValue(destination, 'http://export.example.test/facts');
  requests.click();
  submitForm(target);

  expect(reportedError(name)).toBe('Enter a name.');
  expect(reportedError(destination)).toBe('Enter an HTTPS URL.');
  expect(reportedError(requests)).toBe('Choose between one and four streams.');
  await eventually(() => expect(document.activeElement).toBe(name));
  expect(writes).not.toHaveBeenCalled();

  setFieldValue(name, ' Corrected ');
  setFieldValue(destination, 'https://export.example.test/corrected');
  requests.click();
  submitForm(target);

  await eventually(() => expect(target.querySelector('form')).toBeNull());
  expect(writes.mock.calls).toMatchObject([
    [{ name: 'Corrected', destination: 'https://export.example.test/corrected', streams: ['requests'] }]
  ]);
});

it('lets the operator remove audit events from a project export', async () => {
  const { target, writes } = await mountEditor(() => json(sink), 'New export');
  setFieldValue(findControl(target, 'Name'), 'Search facts');
  setFieldValue(findControl(target, 'HTTPS destination'), 'https://export.example.test/search');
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

it('shows a refused field on its input and any other refusal above the form', async () => {
  const refuse = (field: string, message: string) =>
    json(
      {
        title: 'Validation failed',
        status: 422,
        detail: message,
        errors: { [field]: [{ code: 'validation_failed', message }] }
      },
      422
    );
  const respond = vi
    .fn<() => Response>()
    .mockReturnValueOnce(refuse('destination', 'The endpoint is refused.'))
    .mockReturnValueOnce(refuse('sinks', 'Too many exports.'));
  const { target } = await mountEditor(respond);
  const destination = findControl(target, 'HTTPS destination');
  setFieldValue(destination, 'https://export.example.test/facts?team=a');
  submitForm(target);

  await eventually(() => expect(reportedError(destination)).toBe('The endpoint is refused.'));
  await eventually(() => expect(document.activeElement).toBe(destination));
  expect(target.querySelector('[role="alert"]')).toBeNull();
  expect(destination.value).toBe('https://export.example.test/facts?team=a');

  submitForm(target);

  const summary = () => target.querySelector('[role="alert"]');
  await eventually(() => expect(summary()?.textContent?.trim()).toBe('Too many exports.'));
  await eventually(() => expect(document.activeElement).toBe(summary()));
  expect(reportedError(destination)).toBeUndefined();
  expect(target.querySelector('form')).not.toBeNull();

  vi.stubGlobal(
    'confirm',
    vi.fn(() => true)
  );
  clickButton(target, 'Cancel');
  await eventually(() => expect(target.querySelector('form')).toBeNull());
  expect(target.textContent).not.toContain('Too many exports.');
});

it('asks to discard a changed stream list but not one switched back', async () => {
  const ask = vi.fn(() => false);
  vi.stubGlobal('confirm', ask);
  const { target, button } = mountSinks(['read', 'settings'], signedSink({ streams: ['runs', 'requests'] }));
  await eventually(() => expect(button('Edit')).toBeDefined());
  clickButton(target, 'Edit');
  const close = () => {
    target.querySelector<HTMLButtonElement>('dialog [aria-label="Close"]')?.click();
    flushSync();
  };

  findControl(target, 'requests').click();
  flushSync();
  close();
  expect(ask).toHaveBeenCalledOnce();

  findControl(target, 'requests').click();
  flushSync();
  close();
  expect(ask).toHaveBeenCalledOnce();
  expect(target.querySelector('form')).toBeNull();
});

it('asks before Cancel discards an edited draft', async () => {
  const ask = vi.fn(() => false);
  vi.stubGlobal('confirm', ask);
  const { target, button } = mountSinks(['read', 'settings']);
  await eventually(() => expect(button('Edit')).toBeDefined());
  clickButton(target, 'Edit');
  const name = () => findControl(target, 'Name');
  setFieldValue(name(), 'My draft');

  clickButton(target, 'Cancel');
  expect(ask).toHaveBeenCalledOnce();
  expect(name().value).toBe('My draft');

  ask.mockReturnValue(true);
  clickButton(target, 'Cancel');
  await eventually(() => expect(target.querySelector('form')).toBeNull());
});

async function closeDuringSave() {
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
  await eventually(() => expect(findButton(target, 'Save export')?.disabled).toBe(true));
  vi.stubGlobal(
    'confirm',
    vi.fn(() => true)
  );
  const dialog = target.querySelector('dialog')!;
  const exit = Promise.withResolvers<void>();
  dialog.getAnimations = () => [{ finished: exit.promise } as never];
  target.querySelector<HTMLButtonElement>('dialog [aria-label="Close"]')?.click();
  expect(dialog.open).toBe(false);
  return { target, update, listed, exit };
}

it('keeps a signed export save that lands after its editor closes', async () => {
  const { target, update, listed, exit } = await closeDuringSave();
  exit.resolve();
  await eventually(() => expect(target.querySelector('form')).toBeNull());
  expect(['New export', 'Edit', 'Retire export'].map((name) => findButton(target, name)?.disabled)).toEqual([
    true,
    true,
    true
  ]);
  const renamed = { ...sink, name: 'Renamed facts' };
  listed.mockReturnValue({ items: [renamed] });
  update.resolve(json(renamed));

  await eventually(() => expect(toasts.items.map(({ message }) => message)).toEqual(['Saved Renamed facts']));
  expect(target.querySelector('tbody strong')?.textContent).toBe('Renamed facts');
  expect(findButton(target, 'Edit')?.disabled).toBe(false);
});

it.each([
  { fields: 'no', errors: undefined },
  { fields: 'only', errors: { destination: [{ code: 'validation_failed', message: 'The endpoint is refused.' }] } }
])(
  'reports a signed export refusal with $fields field errors that lands after its editor closes',
  async ({ errors }) => {
    const { target, update, exit } = await closeDuringSave();
    update.resolve(json({ title: 'Validation failed', status: 422, detail: 'The endpoint is refused.', errors }, 422));
    await eventually(() => expect(findButton(target, 'Edit')?.disabled).toBe(false));
    exit.resolve();

    await eventually(() => expect(target.querySelector('form')).toBeNull());
    expect(target.textContent).toContain('The endpoint is refused.');
  }
);

it.each(['New export', 'Edit'] as const)('locks the %s draft until the write settles', async (open) => {
  const pending = Promise.withResolvers<Response>();
  const respond = vi
    .fn<() => Response | Promise<Response>>()
    .mockReturnValueOnce(pending.promise)
    .mockReturnValue(json(sink));
  const { target, writes } = await mountEditor(respond, open);
  const name = findControl(target, 'Name');
  setFieldValue(name, 'Pending export');
  setFieldValue(findControl(target, 'HTTPS destination'), 'https://export.example.test/new');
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
