import { expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue, submitForm } from '#test/mount.js';
import BudgetIncreasesPage from './BudgetIncreasesPage.svelte';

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

  for (const button of target.querySelectorAll('button')) if (button.textContent?.trim() === 'Next') button.click();

  await eventually(() => {
    for (const name of actions) expect(findButton(target, name)?.disabled).toBe(true);
  });
});

it('steps forward and back through budget increase and request pages', async () => {
  const shared = {
    amount: '10',
    window_kind: 'day',
    created_at: '2026-01-01T00:00:00Z',
    expires_at: '2999-01-01T00:00:00Z'
  };
  serve(
    (request) => {
      const url = new URL(request.url);
      const cursor = url.searchParams.get('cursor');
      if (url.pathname === '/api/v1/budget-increases') {
        if (cursor === 'inc-page-2') {
          return json({
            items: [
              {
                ...shared,
                id: 'inc-2',
                reason: 'Second increase page',
                created_by: 'owner',
                target: { kind: 'api_key', id: 'key-2' }
              }
            ]
          });
        }
        return json({
          items: [
            {
              ...shared,
              id: 'inc-1',
              reason: 'First increase page',
              created_by: 'owner',
              target: { kind: 'api_key', id: 'key-1' }
            }
          ],
          next_cursor: 'inc-page-2'
        });
      }
      if (cursor === 'req-page-2') {
        return json({
          items: [
            {
              ...shared,
              id: 'req-2',
              reason: 'Second request page',
              project_id: 'project-2',
              base_cap: '100',
              requested_by: 'member',
              status: 'pending'
            }
          ]
        });
      }
      return json({
        items: [
          {
            ...shared,
            id: 'req-1',
            reason: 'First request page',
            project_id: 'project-1',
            base_cap: '100',
            requested_by: 'member',
            status: 'pending'
          }
        ],
        next_cursor: 'req-page-2'
      });
    },
    ['read', 'keys']
  );

  const { target } = mountWithState(BudgetIncreasesPage, undefined, { attach: true });

  await eventually(() => {
    expect(target.textContent).toContain('First increase page');
    expect(target.textContent).toContain('First request page');
  });

  const increasesNav = target.querySelector<HTMLElement>('nav[aria-label="Budget increase pages"]')!;
  const requestsNav = target.querySelector<HTMLElement>('nav[aria-label="Budget increase request pages"]')!;
  expect(increasesNav).not.toBeNull();
  expect(requestsNav).not.toBeNull();

  expect(findButton(increasesNav, 'Previous')?.disabled).toBe(true);
  expect(findButton(increasesNav, 'Next')?.disabled).toBe(false);
  expect(increasesNav.textContent).toContain('Page 1');

  findButton(increasesNav, 'Next')!.click();
  await eventually(() => {
    expect(target.textContent).toContain('Second increase page');
    expect(increasesNav.textContent).toContain('Page 2');
    expect(findButton(increasesNav, 'Previous')?.disabled).toBe(false);
    expect(findButton(increasesNav, 'Next')?.disabled).toBe(true);
  });

  findButton(increasesNav, 'Previous')!.click();
  await eventually(() => {
    expect(target.textContent).toContain('First increase page');
    expect(increasesNav.textContent).toContain('Page 1');
    expect(findButton(increasesNav, 'Previous')?.disabled).toBe(true);
    expect(findButton(increasesNav, 'Next')?.disabled).toBe(false);
  });

  expect(findButton(requestsNav, 'Previous')?.disabled).toBe(true);
  expect(findButton(requestsNav, 'Next')?.disabled).toBe(false);
  expect(requestsNav.textContent).toContain('Page 1');

  findButton(requestsNav, 'Next')!.click();
  await eventually(() => {
    expect(target.textContent).toContain('Second request page');
    expect(requestsNav.textContent).toContain('Page 2');
    expect(findButton(requestsNav, 'Previous')?.disabled).toBe(false);
    expect(findButton(requestsNav, 'Next')?.disabled).toBe(true);
  });

  findButton(requestsNav, 'Previous')!.click();
  await eventually(() => {
    expect(target.textContent).toContain('First request page');
    expect(requestsNav.textContent).toContain('Page 1');
    expect(findButton(requestsNav, 'Previous')?.disabled).toBe(true);
    expect(findButton(requestsNav, 'Next')?.disabled).toBe(false);
  });
});

it('resolves entity names, links, srContext labels, and end-user digests across increases and requests with deleted-entity fallbacks', async () => {
  const shared = {
    amount: '25',
    window_kind: 'day',
    created_at: '2026-01-01T00:00:00Z',
    expires_at: '2999-01-01T00:00:00Z'
  };
  const longDigest = '0123456789abcdef0123456789abcdef';
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/project-memberships') return json({ items: [{ id: 'proj-1', name: 'Checkout API' }] });
      if (path === '/api/v1/api-keys') return json({ items: [{ id: 'key-1', name: 'Prod Gateway Key' }] });
      if (path === '/api/v1/budget-groups') return json({ items: [{ id: 'bg-1', name: 'Core Platform' }] });
      if (path === '/api/v1/organizations') return json({ items: [{ id: 'org-1', name: 'Acme Corp' }] });
      if (path === '/api/v1/users')
        return json({
          items: [
            { id: 'user-1', display_name: 'Ada Lovelace', email: 'ada@example.com' },
            { id: 'user-2', display_name: '', email: 'ops@example.com' }
          ]
        });
      if (path === '/api/v1/budget-increases')
        return json({
          items: [
            {
              ...shared,
              id: 'inc-proj',
              reason: 'Project launch',
              created_by: 'user-1',
              target: { kind: 'project', id: 'proj-1' }
            },
            {
              ...shared,
              id: 'inc-key',
              reason: 'Key route spike',
              created_by: 'user-2',
              target: { kind: 'key_route', id: 'key-1', route: 'chat/prod' }
            },
            {
              ...shared,
              id: 'inc-bg',
              reason: 'Group headroom',
              created_by: 'user-1',
              target: { kind: 'budget_group', id: 'bg-1' }
            },
            {
              ...shared,
              id: 'inc-org',
              reason: 'Org headroom',
              created_by: 'user-deleted',
              target: { kind: 'organization', id: 'org-1' }
            },
            {
              ...shared,
              id: 'inc-digest',
              reason: 'End user burst',
              created_by: 'user-1',
              target: { kind: 'project_end_user', id: 'proj-deleted', end_user_digest: longDigest }
            }
          ]
        });
      if (path === '/api/v1/budget-increase-requests')
        return json({
          items: [
            {
              ...shared,
              id: 'req-1',
              project_id: 'proj-1',
              base_cap: '100',
              reason: 'Traffic surge',
              requested_by: 'user-1',
              status: 'pending'
            },
            {
              ...shared,
              id: 'req-deleted',
              project_id: 'proj-deleted',
              base_cap: '50',
              reason: 'Legacy project',
              requested_by: 'user-deleted',
              status: 'pending'
            }
          ]
        });
      return json({ items: [] });
    },
    ['read', 'keys', 'access_read']
  );

  const { target } = mountWithState(BudgetIncreasesPage, undefined, { attach: true });

  await eventually(() => {
    expect(target.querySelector('a[href="/projects/proj-1"]')?.textContent?.trim()).toBe('Checkout API');
    expect(target.querySelector('a[href="/keys/key-1"]')?.textContent?.trim()).toBe('Prod Gateway Key');
    expect(target.querySelector('a[href="/budgets/groups"]')?.textContent?.trim()).toBe('Core Platform');
    expect(target.textContent).toContain('Acme Corp');
    expect(target.textContent).toContain('Ada Lovelace');
    expect(target.textContent).toContain('ops@example.com');
  });

  // Organization has no detail route but renders resolved name with copyable ID.
  expect(target.querySelector('button[aria-label="Copy organization ID org-1"]')).not.toBeNull();
  // Route and end-user hash are clearly labeled; long hash is truncated.
  expect(target.textContent).toContain('Route: chat/prod');
  expect(target.textContent).toContain('End-user hash:');
  expect(target.textContent).toContain('0123456789ab…');

  // Deleted project and user fall back cleanly to raw IDs.
  expect(target.textContent).toContain('proj-deleted');
  expect(target.textContent).toContain('user-deleted');

  // Approve and Decline srContext announce the resolved project name when available, falling back to raw ID.
  const requestButtons = [...target.querySelectorAll<HTMLButtonElement>('section button')];
  const approveResolved = requestButtons.find(
    (btn) => btn.textContent?.includes('Approve') && btn.textContent?.includes('budget increase for Checkout API')
  );
  const declineResolved = requestButtons.find(
    (btn) => btn.textContent?.includes('Decline') && btn.textContent?.includes('budget increase for Checkout API')
  );
  const approveDeleted = requestButtons.find(
    (btn) => btn.textContent?.includes('Approve') && btn.textContent?.includes('budget increase for proj-deleted')
  );
  expect(approveResolved).toBeDefined();
  expect(declineResolved).toBeDefined();
  expect(approveDeleted).toBeDefined();
});

it('falls back to raw IDs without unauthorized lookup fetches or entity links when permissions are missing', async () => {
  const requestedPaths: string[] = [];
  const shared = {
    amount: '15',
    window_kind: 'day',
    reason: 'Restricted check',
    created_at: '2026-01-01T00:00:00Z',
    expires_at: '2999-01-01T00:00:00Z'
  };
  serve((request) => {
    const path = new URL(request.url).pathname;
    requestedPaths.push(path);
    if (path === '/api/v1/budget-increases')
      return json({
        items: [{ ...shared, id: 'inc-1', created_by: 'user-1', target: { kind: 'project', id: 'proj-1' } }]
      });
    if (path === '/api/v1/budget-increase-requests')
      return json({
        items: [
          { ...shared, id: 'req-1', project_id: 'proj-2', base_cap: '100', requested_by: 'user-2', status: 'pending' }
        ]
      });
    return json({ items: [] });
  }, []);

  const { target } = mountWithState(BudgetIncreasesPage, undefined, { attach: true });

  await eventually(() => {
    expect(target.textContent).toContain('proj-1');
    expect(target.textContent).toContain('proj-2');
    expect(target.textContent).toContain('user-1');
    expect(target.textContent).toContain('user-2');
  });

  for (const forbidden of [
    '/api/v1/project-memberships',
    '/api/v1/api-keys',
    '/api/v1/budget-groups',
    '/api/v1/organizations',
    '/api/v1/users'
  ]) {
    expect(requestedPaths).not.toContain(forbidden);
  }
  expect(target.querySelector('a[href="/projects/proj-1"]')).toBeNull();
  expect(target.querySelector('a[href="/projects/proj-2"]')).toBeNull();
});
