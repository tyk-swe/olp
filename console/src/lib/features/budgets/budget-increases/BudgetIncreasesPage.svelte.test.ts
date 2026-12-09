import { expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue, submitForm } from '#test/mount.js';
import BudgetIncreasesPage from './BudgetIncreasesPage.svelte';
import { increaseDraft, validateIncrease } from './increaseDraft';

function mountPage(written: (request: Request) => Response) {
  serve((request) => (request.method === 'GET' ? json({ items: [] }) : written(request)), ['read', 'keys']);
  mountWithState(BudgetIncreasesPage, undefined, { attach: true });
}

async function openDialog(button: string) {
  await eventually(() => expect(findButton(document, button)).toBeDefined());
  findButton(document, button)!.click();
  await eventually(() => expect(document.querySelector('dialog form')).not.toBeNull());
  const dialog = document.querySelector('dialog')!;
  return {
    dialog,
    input: (label: string) => findControl(dialog, label),
    select: (label: string) => findControl(dialog, label, HTMLSelectElement)
  };
}

it('reports a refused increase at the input that holds the mistake', async () => {
  const written = vi.fn(() =>
    json(
      {
        title: 'The request is invalid.',
        status: 422,
        errors: { expires_at: [{ code: 'invalid', message: 'Refused expires_at.' }] }
      },
      422
    )
  );
  mountPage(written);
  const { dialog, input } = await openDialog('New increase');
  setFieldValue(input('API key ID'), 'key-1');
  setFieldValue(input('Additional USD'), 'ten');
  setFieldValue(input('Reason'), 'Launch week');
  submitForm(dialog);
  await eventually(() => expect(reportedError(input('Additional USD'))).toContain('positive decimals'));
  expect(written).not.toHaveBeenCalled();

  setFieldValue(input('Additional USD'), '10');
  submitForm(dialog);
  await eventually(() => expect(reportedError(input('Earlier expiry (optional)'))).toBe('Refused expires_at.'));
  expect(reportedError(input('Additional USD'))).toBeUndefined();
  expect(written).toHaveBeenCalledOnce();
});

it('reports every missing value of an increase request at its input', async () => {
  const written = vi.fn(() => json({}));
  mountPage(written);
  const { dialog, input, select } = await openDialog('Request increase');
  submitForm(dialog);
  await eventually(() => expect(reportedError(input('Reason'))).toBe('Supply a reason.'));
  expect(reportedError(select('Project'))).toBe('Choose a project.');
  expect(reportedError(input('Additional USD'))).toBe('Supply a positive USD amount.');
  expect(written).not.toHaveBeenCalled();
});

it('starts a fresh draft after granting an increase', async () => {
  const written = vi.fn(() => json({ expires_at: '2099-01-01T00:00:00Z' }, 201));
  mountPage(written);
  const { dialog, input, select } = await openDialog('New increase');
  setFieldValue(select('Budget boundary'), 'key_route', 'change');
  setFieldValue(input('API key ID'), 'key-1');
  setFieldValue(input('Route slug'), 'route-1');
  setFieldValue(select('Budget window'), 'week', 'change');
  setFieldValue(input('Additional USD'), '10');
  setFieldValue(input('Reason'), 'Launch week');
  setFieldValue(input('Earlier expiry (optional)'), '2099-01-01T00:00');
  submitForm(dialog);
  await eventually(() => expect(document.querySelector('dialog')).toBeNull());
  expect(written).toHaveBeenCalledOnce();

  const next = await openDialog('New increase');
  expect(next.select('Budget boundary').value).toBe('api_key');
  expect(next.select('Budget window').value).toBe('day');
  for (const label of ['API key ID', 'Additional USD', 'Reason', 'Earlier expiry (optional)'])
    expect(next.input(label).value).toBe('');
});

it('rejects a half-typed earlier expiry instead of defaulting to window end', () => {
  const draft = { ...increaseDraft(), resourceId: 'key-1', amount: '10', reason: 'Launch week', expires: '' };
  expect(validateIncrease(draft, true)).toMatchObject({
    ok: false,
    fieldErrors: { expires: 'Enter a complete date and time, or leave it blank.' }
  });
});

it('keeps previous rows read only while the next page loads', async () => {
  const shared = {
    amount: '10',
    window_kind: 'day',
    reason: 'Launch week',
    created_at: '2026-01-01T00:00:00Z',
    expires_at: '2999-01-01T00:00:00Z'
  };
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.searchParams.has('cursor')) return new Promise<Response>(() => {});
      if (url.pathname === '/api/v1/budget-increases')
        return json({
          items: [{ ...shared, id: 'increase', created_by: 'owner', target: { kind: 'api_key', id: 'key' } }],
          next_cursor: 'older'
        });
      return json({
        items: [
          {
            ...shared,
            id: 'request',
            project_id: 'project',
            base_cap: '100',
            requested_by: 'member',
            status: 'pending'
          }
        ],
        next_cursor: 'older'
      });
    },
    ['read', 'keys']
  );
  const { target } = mountWithState(BudgetIncreasesPage, undefined, { attach: true });
  const actions = ['Revoke', 'Approve', 'Decline'];
  await eventually(() => {
    for (const name of actions) expect(findButton(target, name)?.disabled).toBe(false);
  });

  for (const button of target.querySelectorAll('button')) if (button.textContent?.trim() === 'Older') button.click();

  await eventually(() => {
    for (const name of actions) expect(findButton(target, name)?.disabled).toBe(true);
  });
});
