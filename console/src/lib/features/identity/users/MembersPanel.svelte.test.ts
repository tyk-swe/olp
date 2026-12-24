import { expect, it, vi } from 'vitest';
import { flushSync, tick } from 'svelte';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import MembersPanel from './MembersPanel.svelte';

const member = {
  id: '00000000-0000-4000-8000-000000000002',
  email: 'dev@example.test',
  display_name: 'Dana Developer',
  role: 'developer',
  access_scope: 'global',
  active: true,
  etag: 'member-etag',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z'
};

it('changes a member role only after the change is confirmed', async () => {
  const patched = vi.fn<(body: unknown) => void>();
  const write = Promise.withResolvers<Response>();
  serve(
    routes({
      'PATCH /api/v1/users/*': async (request) => {
        patched(await request.json());
        return write.promise;
      },
      '/api/v1/auth/capabilities': { local_login_enabled: true, oidc_login_enabled: false },
      'GET /api/v1/users': {
        items: [member, { ...member, id: 'other-member', display_name: 'Other member', active: false }]
      }
    }),
    ['read', 'access']
  );
  const { target } = mountWithState(MembersPanel, undefined, { attach: true });
  const button = (label: string) => findButton(target, label);
  const chooseOperator = () => {
    const radio = target.querySelector<HTMLInputElement>('input[name="role"][value="operator"]');
    expect(radio).not.toBeNull();
    radio?.click();
    flushSync();
  };

  await eventually(() => expect(button('Change access')).toBeDefined());
  button('Change access')?.click();
  flushSync();
  chooseOperator();
  button('Cancel')?.click();
  flushSync();
  await Promise.resolve();
  expect(patched).not.toHaveBeenCalled();

  button('Change access')?.click();
  flushSync();
  chooseOperator();
  button('Save and sign them out')?.click();
  await eventually(() =>
    expect(patched).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ role: 'operator' }))
  );
  expect(button('Deactivate')?.disabled).toBe(true);
  expect(button('Reactivate')?.disabled).toBe(true);
  write.resolve(json({ ...member, role: 'operator', etag: 'saved' }));
  await eventually(() => expect(button('Deactivate')?.disabled).toBe(false));
  expect(button('Reactivate')?.disabled).toBe(false);
});

it('names each person whose bulk change failed', async () => {
  const second = { ...member, id: 'second-member', display_name: 'Sam Second' };
  serve(
    routes({
      'GET /api/v1/users': { items: [member, second] },
      [`PATCH /api/v1/users/${member.id}`]: { ...member, active: false },
      'PATCH /api/v1/users/*': json({ title: 'Conflict', status: 409, detail: 'This member changed.' }, 409)
    }),
    ['access_read', 'access']
  );
  const { target } = mountWithState(MembersPanel, undefined, { attach: true });
  const selectAll = () => target.querySelector<HTMLInputElement>('input[aria-label="Select everyone on this page"]');

  await eventually(() => expect(selectAll()?.disabled).toBe(false));
  selectAll()?.click();
  flushSync();
  clickButton(target, 'Apply');
  const confirmation = await eventually(() => {
    const dialog = document.querySelector('dialog');
    expect(dialog).not.toBeNull();
    return dialog!;
  });
  clickButton(confirmation, 'Deactivate');

  await eventually(() =>
    expect(target.querySelector('[role="alert"]')?.textContent?.trim()).toBe('Sam Second: This member changed.')
  );
});

it('keeps the current rows read only while the next page loads', async () => {
  const nextPage = Promise.withResolvers<Response>();
  serve(
    routes({
      'GET /api/v1/users': (request) =>
        new URL(request.url).searchParams.has('cursor')
          ? nextPage.promise
          : { items: [member], next_cursor: 'next-page' }
    }),
    ['access_read', 'access']
  );
  const { target } = mountWithState(MembersPanel);
  await eventually(() => expect(findButton(target, 'Deactivate')?.disabled).toBe(false));

  clickButton(target, 'Next');

  await eventually(() => expect(findButton(target, 'Deactivate')?.disabled).toBe(true));
  expect(findButton(target, 'Change access')?.disabled).toBe(true);
  expect(target.textContent).toContain(member.display_name);

  nextPage.resolve(json({ items: [{ ...member, id: 'later-member', display_name: 'Lee Later' }], next_cursor: null }));
  await eventually(() => expect(findButton(target, 'Deactivate')?.disabled).toBe(false));
  expect(target.textContent).toContain('Lee Later');
  expect(target.textContent).not.toContain(member.display_name);
});

it('shows access update errors inside the dialog without duplicating them behind the backdrop', async () => {
  serve(
    routes({
      'GET /api/v1/users': { items: [member] },
      [`PATCH /api/v1/users/${member.id}`]: json(
        {
          type: 'https://openllmproxy.dev/problems/etag_mismatch',
          title: 'Precondition Failed',
          status: 412,
          detail: 'Member changed elsewhere.'
        },
        412
      )
    }),
    ['access_read', 'access']
  );
  const { target } = mountWithState(MembersPanel, undefined, { attach: true });

  await eventually(() => expect(findButton(target, 'Change access')).toBeDefined());
  clickButton(target, 'Change access');

  const dialog = await eventually(() => {
    const el = target.querySelector<HTMLDialogElement>('dialog');
    expect(el?.open).toBe(true);
    return el!;
  });

  const operatorRadio = dialog.querySelector<HTMLInputElement>('input[name="role"][value="operator"]');
  expect(operatorRadio).not.toBeNull();
  operatorRadio?.click();
  flushSync();

  clickButton(dialog, 'Save and sign them out');

  await eventually(() =>
    expect(dialog.querySelector('[role="alert"]')?.textContent?.trim()).toBe('Member changed elsewhere.')
  );
  expect(dialog.open).toBe(true);
  // Only the alert inside the open dialog is rendered; no duplicate behind the backdrop.
  expect(target.querySelectorAll('[role="alert"]')).toHaveLength(1);

  // Cancelling and confirming discard clears the error so reopening starts clean.
  clickButton(dialog, 'Cancel');
  const confirm = await eventually(() => {
    const dialogs = [...target.querySelectorAll<HTMLDialogElement>('dialog')];
    const discard = dialogs.find((el) => el !== dialog && el.open);
    expect(discard).toBeDefined();
    return discard!;
  });
  clickButton(confirm, 'Discard changes');
  await eventually(() => expect(target.querySelector('dialog')).toBeNull());
  expect(target.querySelector('[role="alert"]')).toBeNull();

  clickButton(target, 'Change access');
  const reopened = await eventually(() => {
    const el = target.querySelector<HTMLDialogElement>('dialog');
    expect(el?.open).toBe(true);
    return el!;
  });
  expect(reopened.querySelector('[role="alert"]')).toBeNull();
});

it('moves focus to the select-all checkbox when clearing or completing bulk member updates', async () => {
  serve(
    routes({
      'GET /api/v1/users': { items: [member] },
      [`PATCH /api/v1/users/${member.id}`]: { ...member, active: false }
    }),
    ['access_read', 'access']
  );
  const { target } = mountWithState(MembersPanel, undefined, { attach: true });
  const selectAll = () => target.querySelector<HTMLInputElement>('input[aria-label="Select everyone on this page"]')!;

  await eventually(() => expect(selectAll().disabled).toBe(false));
  selectAll().click();
  flushSync();

  const bulkRegion = () => target.querySelector<HTMLElement>('[aria-label="Selected people"]');
  expect(bulkRegion()).not.toBeNull();

  const clearButton = findButton(bulkRegion()!, 'Clear')!;
  clearButton.focus();
  clearButton.click();
  flushSync();
  await tick();

  expect(bulkRegion()).toBeNull();
  expect(document.activeElement).toBe(selectAll());

  selectAll().click();
  flushSync();
  const applyButton = findButton(bulkRegion()!, 'Apply')!;
  applyButton.focus();
  applyButton.click();
  flushSync();

  const confirmation = await eventually(() => {
    const dialog = document.querySelector('dialog');
    expect(dialog).not.toBeNull();
    return dialog!;
  });
  clickButton(confirmation, 'Deactivate');

  await eventually(() => expect(bulkRegion()).toBeNull());
  await eventually(() => expect(document.activeElement).toBe(selectAll()));
});
