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

it('resolves entity names, links, truncated digests, and accessible button context across budget increases and requests', async () => {
  const shared = {
    amount: '25',
    window_kind: 'day',
    reason: 'Peak traffic',
    created_at: '2026-01-01T00:00:00Z',
    expires_at: '2999-01-01T00:00:00Z'
  };
  const digest = 'abcdef0123456789abcdef0123456789';
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/budget-increases') {
        return json({
          items: [
            { ...shared, id: 'inc-proj', created_by: 'user-1', target: { kind: 'project', id: 'proj-1' } },
            {
              ...shared,
              id: 'inc-key-route',
              created_by: 'user-2',
              target: { kind: 'key_route', id: 'key-1', route: 'chat/prod' }
            },
            { ...shared, id: 'inc-bg', created_by: 'user-1', target: { kind: 'budget_group', id: 'bg-1' } },
            { ...shared, id: 'inc-org', created_by: 'user-1', target: { kind: 'organization', id: 'org-1' } },
            {
              ...shared,
              id: 'inc-eu',
              created_by: 'user-1',
              target: { kind: 'project_end_user', id: 'proj-1', end_user_digest: digest }
            },
            { ...shared, id: 'inc-deleted', created_by: 'user-missing', target: { kind: 'api_key', id: 'key-missing' } }
          ]
        });
      }
      if (path === '/api/v1/budget-increase-requests') {
        return json({
          items: [
            {
              ...shared,
              id: 'req-1',
              project_id: 'proj-1',
              base_cap: '100',
              requested_by: 'user-1',
              status: 'pending'
            },
            {
              ...shared,
              id: 'req-deleted',
              project_id: 'proj-missing',
              base_cap: '100',
              requested_by: 'user-missing',
              status: 'pending'
            }
          ]
        });
      }
      if (path === '/api/v1/project-memberships') return json({ items: [{ id: 'proj-1', name: 'Billing Platform' }] });
      if (path === '/api/v1/api-keys') return json({ items: [{ id: 'key-1', name: 'Production Key' }] });
      if (path === '/api/v1/budget-groups') return json({ items: [{ id: 'bg-1', name: 'Core AI Pool' }] });
      if (path === '/api/v1/organizations') return json({ items: [{ id: 'org-1', name: 'Acme Corp' }] });
      if (path === '/api/v1/users') {
        return json({
          items: [
            { id: 'user-1', display_name: 'Alice Admin', email: 'alice@example.com' },
            { id: 'user-2', display_name: '', email: 'bob@example.com' }
          ]
        });
      }
      return json({ items: [] });
    },
    ['read', 'keys', 'access_read']
  );

  const { target } = mountWithState(BudgetIncreasesPage, undefined, { attach: true });

  await eventually(() => {
    expect(target.querySelector('a[href="/projects/proj-1"]')?.textContent?.trim()).toBe('Billing Platform');
    expect(target.querySelector('a[href="/keys/key-1"]')?.textContent?.trim()).toBe('Production Key');
    expect(target.querySelector('a[href="/budgets/groups"]')?.textContent?.trim()).toBe('Core AI Pool');
    expect(target.textContent).toContain('Acme Corp');
    expect(target.textContent).toContain('Alice Admin');
    expect(target.textContent).toContain('bob@example.com');
  });

  // Organization has no detail route, so it renders as plain text with a copy button.
  expect(target.querySelector('a[href*="org-1"]')).toBeNull();
  expect(target.querySelector('button[aria-label="Copy organization ID org-1"]')).not.toBeNull();

  // Route and end-user digest are clearly labeled, and digest is truncated with a popover trigger.
  expect(target.textContent).toContain('Route chat/prod');
  expect(target.textContent).toContain('End user');
  expect(target.textContent).toContain('abcdef012345');
  expect(target.querySelector('button[aria-label="End user digest"]')).toBeNull();
  expect(target.querySelector('.truncated-trigger')?.textContent).toBeTruthy();

  // Deleted entities fall back cleanly to raw IDs.
  expect(target.textContent).toContain('key-missing');
  expect(target.textContent).toContain('proj-missing');
  expect(target.textContent).toContain('user-missing');

  // Approve and Decline buttons announce resolved project name or fall back to raw project ID.
  const buttons = [...target.querySelectorAll<HTMLButtonElement>('button')];
  expect(
    buttons.some((btn) => btn.textContent?.includes('Approve') && btn.textContent?.includes('Billing Platform'))
  ).toBe(true);
  expect(
    buttons.some((btn) => btn.textContent?.includes('Decline') && btn.textContent?.includes('Billing Platform'))
  ).toBe(true);
  expect(buttons.some((btn) => btn.textContent?.includes('Approve') && btn.textContent?.includes('proj-missing'))).toBe(
    true
  );
});

it('falls back to raw IDs without issuing lookup queries or clickable links when permissions are missing', async () => {
  const shared = {
    amount: '15',
    window_kind: 'day',
    reason: 'Restricted view',
    created_at: '2026-01-01T00:00:00Z',
    expires_at: '2999-01-01T00:00:00Z'
  };
  const requestedPaths: string[] = [];
  serve((request) => {
    const path = new URL(request.url).pathname;
    requestedPaths.push(path);
    if (path === '/api/v1/budget-increases') {
      return json({
        items: [{ ...shared, id: 'inc-1', created_by: 'user-1', target: { kind: 'project', id: 'proj-1' } }]
      });
    }
    if (path === '/api/v1/budget-increase-requests') {
      return json({
        items: [
          { ...shared, id: 'req-1', project_id: 'proj-1', base_cap: '50', requested_by: 'user-1', status: 'pending' }
        ]
      });
    }
    return json({ items: [] });
  }, []);

  const { target } = mountWithState(BudgetIncreasesPage, undefined, { attach: true });

  await eventually(() => {
    expect(target.textContent).toContain('proj-1');
    expect(target.textContent).toContain('user-1');
  });

  expect(target.querySelector('tbody a')).toBeNull();
  for (const forbidden of [
    '/api/v1/project-memberships',
    '/api/v1/api-keys',
    '/api/v1/budget-groups',
    '/api/v1/organizations',
    '/api/v1/users'
  ]) {
    expect(requestedPaths).not.toContain(forbidden);
  }
});

it('requires confirmation before approving or declining a pending budget increase request', async () => {
  const postedPaths: string[] = [];
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'POST') {
        postedPaths.push(path);
        return json({}, 200);
      }
      if (path === '/api/v1/budget-increase-requests') {
        return json({
          items: [
            {
              id: 'req-1',
              project_id: 'proj-1',
              amount: '40',
              window_kind: 'week',
              base_cap: '100',
              reason: 'Q4 spike',
              requested_by: 'member',
              status: 'pending',
              created_at: '2026-01-01T00:00:00Z'
            },
            {
              id: 'req-2',
              project_id: 'proj-missing',
              amount: '15',
              window_kind: 'month',
              base_cap: '200',
              reason: 'Fallback check',
              requested_by: 'member',
              status: 'pending',
              created_at: '2026-01-02T00:00:00Z'
            }
          ]
        });
      }
      if (path === '/api/v1/project-memberships') {
        return json({ items: [{ id: 'proj-1', name: 'Billing Platform' }] });
      }
      return json({ items: [] });
    },
    ['read', 'keys']
  );

  const { target } = mountWithState(BudgetIncreasesPage, undefined, { attach: true });

  await eventually(() => {
    expect(target.textContent).toContain('Billing Platform');
    expect(target.textContent).toContain('proj-missing');
  });

  const rowButton = (label: string, projectLabel: string) =>
    [...target.querySelectorAll<HTMLButtonElement>('button')].find(
      (btn) => btn.textContent?.includes(label) && btn.textContent?.includes(projectLabel)
    )!;

  // Canceling Approve sends no POST request.
  rowButton('Approve', 'Billing Platform').click();
  await eventually(() => expect(document.querySelector('dialog[open]')).not.toBeNull());
  const approveDialog = document.querySelector('dialog[open]')!;
  expect(approveDialog.textContent).toContain('+$40');
  expect(approveDialog.textContent).toContain('Week');
  expect(approveDialog.textContent).toContain('Billing Platform');
  expect(findButton(approveDialog, 'Approve increase')?.className).not.toContain('danger');
  findButton(approveDialog, 'Cancel')!.click();
  await eventually(() => expect(document.querySelector('dialog[open]')).toBeNull());
  expect(postedPaths).toEqual([]);

  // Confirming Approve sends the approve POST request.
  rowButton('Approve', 'Billing Platform').click();
  await eventually(() => expect(document.querySelector('dialog[open]')).not.toBeNull());
  findButton(document.querySelector('dialog[open]')!, 'Approve increase')!.click();
  await eventually(() => expect(postedPaths).toEqual(['/api/v1/budget-increase-requests/req-1/approve']));
  await eventually(() => expect(document.querySelector('dialog[open]')).toBeNull());

  // Canceling Decline sends no POST request and falls back to raw project_id when name is unavailable.
  rowButton('Decline', 'proj-missing').click();
  await eventually(() => expect(document.querySelector('dialog[open]')).not.toBeNull());
  const declineDialog = document.querySelector('dialog[open]')!;
  expect(declineDialog.textContent).toContain('+$15');
  expect(declineDialog.textContent).toContain('Month');
  expect(declineDialog.textContent).toContain('proj-missing');
  expect(findButton(declineDialog, 'Decline request')?.className).toContain('danger');
  findButton(declineDialog, 'Cancel')!.click();
  await eventually(() => expect(document.querySelector('dialog[open]')).toBeNull());
  expect(postedPaths).toEqual(['/api/v1/budget-increase-requests/req-1/approve']);

  // Confirming Decline sends the decline POST request.
  rowButton('Decline', 'proj-missing').click();
  await eventually(() => expect(document.querySelector('dialog[open]')).not.toBeNull());
  findButton(document.querySelector('dialog[open]')!, 'Decline request')!.click();
  await eventually(() =>
    expect(postedPaths).toEqual([
      '/api/v1/budget-increase-requests/req-1/approve',
      '/api/v1/budget-increase-requests/req-2/decline'
    ])
  );
});

it('snapshots the draft baseline when opening the request drawer from the empty state', async () => {
  mountPage(() => json({}, 201));

  const requestButtons = () =>
    [...document.querySelectorAll<HTMLButtonElement>('button')].filter(
      (btn) => btn.textContent?.trim() === 'Request increase'
    );

  // Wait for both the toolbar button and the empty-state action button to render.
  await eventually(() => expect(requestButtons().length).toBe(2));

  // Open from the toolbar, modify the draft, and discard to close (draft retains the modified value).
  requestButtons()[0]!.click();
  await eventually(() => expect(document.querySelector('dialog form')).not.toBeNull());
  const firstDialog = document.querySelector('dialog')!;
  setFieldValue(findControl(firstDialog, 'Reason'), 'Carry-over draft');
  findButton(firstDialog, 'Cancel')!.click();
  await eventually(() => expect(findButton(document, 'Discard changes')).toBeDefined());
  findButton(document, 'Discard changes')!.click();
  await eventually(() => expect(document.querySelector('dialog')).toBeNull());

  // Reopen from the empty-state button; baseline should match current draft so Cancel closes immediately.
  requestButtons()[1]!.click();
  await eventually(() => expect(document.querySelector('dialog form')).not.toBeNull());
  const secondDialog = document.querySelector('dialog')!;
  expect(findControl(secondDialog, 'Reason').value).toBe('Carry-over draft');
  findButton(secondDialog, 'Cancel')!.click();
  await eventually(() => expect(document.querySelector('dialog')).toBeNull());
  expect(findButton(document, 'Discard changes')).toBeUndefined();
});
