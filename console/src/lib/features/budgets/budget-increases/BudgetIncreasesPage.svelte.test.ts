import { beforeEach, expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue, submitForm } from '#test/mount.js';

const navigation = vi.hoisted(() => ({
  url: new URL('http://console.test/budgets/increases'),
  goto: vi.fn(async (href: string) => {
    navigation.url = new URL(href, 'http://console.test');
  })
}));

vi.mock('$app/state', () => ({
  page: {
    get url() {
      return navigation.url;
    }
  }
}));

vi.mock('$app/navigation', () => ({ goto: navigation.goto }));

const { default: BudgetIncreasesPage } = await import('./BudgetIncreasesPage.svelte');

const SAMPLE_DIGEST_A = 'a4f91c8e00112233445566778899aabbccddeeff0011223344556677889939d2';
const SAMPLE_DIGEST_B = '7c12be0400112233445566778899aabbccddeeff0011223344556677889988a1';

beforeEach(() => {
  navigation.url = new URL('http://console.test/budgets/increases');
  navigation.goto.mockClear();
});

function mountPage(
  written: (request: Request) => Response,
  operations: Parameters<typeof serve>[1] = ['read', 'keys']
) {
  serve((request) => (request.method === 'GET' ? json({ items: [] }) : written(request)), operations);
  return mountWithState(BudgetIncreasesPage, undefined, { attach: true });
}

function selectTab(container: ParentNode, label: 'Approval requests' | 'Direct grants') {
  const radio = [...container.querySelectorAll<HTMLLabelElement>('label.segmented-item')]
    .find((item) => item.textContent?.includes(label))
    ?.querySelector<HTMLInputElement>('input[type="radio"]');
  expect(radio, `segmented tab ${label}`).toBeDefined();
  radio!.click();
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
  setFieldValue(input('API key'), 'key-1');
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
  setFieldValue(input('API key'), 'key-1');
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
  for (const label of ['API key', 'Additional USD', 'Reason', 'Earlier expiry (optional)'])
    expect(next.input(label).value).toBe('');
});

it('defaults requesters without canCreate to Approval requests with resolved project names', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/project-memberships') {
        return json({ items: [{ id: 'proj-1', name: 'Support Bot Prod' }] });
      }
      if (url.pathname === '/api/v1/budget-increase-requests') {
        return json({
          items: [
            {
              id: 'req-1',
              project_id: 'proj-1',
              window_kind: 'day',
              amount: '50',
              base_cap: '200',
              reason: 'Customer onboarding spike',
              requested_by: 'member-1',
              status: 'pending',
              created_at: '2026-01-01T00:00:00Z'
            }
          ]
        });
      }
      return json({ items: [] });
    },
    ['read']
  );

  const { target } = mountWithState(BudgetIncreasesPage, undefined, { attach: true });

  await eventually(() => {
    expect(target.textContent).toContain('Support Bot Prod');
    expect(target.textContent).toContain('Customer onboarding spike');
  });

  // Only one table, one toolbar primary CTA, and no Direct grants CTA for requesters
  expect(target.querySelectorAll('table')).toHaveLength(1);
  expect(findButton(target, 'Request increase')).toBeDefined();
  expect(findButton(target, 'New increase')).toBeUndefined();
});

it('opens reviewers on Approval requests when pending requests exist and syncs tab switches to the URL', async () => {
  const shared = {
    amount: '250',
    window_kind: 'day',
    created_at: '2026-01-01T00:00:00Z',
    expires_at: '2999-01-01T00:00:00Z'
  };
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/project-memberships') {
        return json({ items: [{ id: 'proj-1', name: 'Core Platform' }] });
      }
      if (url.pathname === '/api/v1/api-keys') {
        return json({ items: [{ id: 'key-1', name: 'support-bot-prod' }] });
      }
      if (url.pathname === '/api/v1/budget-increase-requests') {
        return json({
          items: [
            {
              ...shared,
              id: 'req-1',
              project_id: 'proj-1',
              base_cap: '100',
              reason: 'Pending queue item',
              requested_by: 'other-user',
              status: 'pending'
            }
          ]
        });
      }
      if (url.pathname === '/api/v1/budget-increases') {
        return json({
          items: [
            {
              ...shared,
              id: 'inc-1',
              reason: 'Direct grant item',
              created_by: 'owner',
              target: { kind: 'api_key', id: 'key-1' }
            }
          ]
        });
      }
      return json({ items: [] });
    },
    ['read', 'keys']
  );

  const { target } = mountWithState(BudgetIncreasesPage, undefined, { attach: true });

  await eventually(() => {
    expect(target.textContent).toContain('Pending queue item');
    expect(target.textContent).toContain('Core Platform');
  });
  expect(target.querySelectorAll('table')).toHaveLength(1);
  expect(target.querySelector('.segment-badge')?.textContent).toContain('1');
  expect(findButton(target, 'Request increase')).toBeDefined();
  expect(findButton(target, 'New increase')).toBeUndefined();

  selectTab(target, 'Direct grants');
  await eventually(() => {
    expect(target.textContent).toContain('Direct grant item');
    expect(target.textContent).toContain('support-bot-prod');
  });
  expect(navigation.goto).toHaveBeenCalledWith('/budgets/increases?view=grants', { replace: true, reset: false });
  expect(target.querySelectorAll('table')).toHaveLength(1);
  expect(findButton(target, 'New increase')).toBeDefined();
  expect(findButton(target, 'Request increase')).toBeUndefined();
});

it('respects ?view=grants bookmark even when pending requests exist', async () => {
  navigation.url = new URL('http://console.test/budgets/increases?view=grants');
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/budget-increase-requests') {
        return json({
          items: [
            {
              id: 'req-1',
              project_id: 'proj-1',
              window_kind: 'day',
              amount: '10',
              base_cap: '100',
              reason: 'Waiting',
              requested_by: 'other-user',
              status: 'pending',
              created_at: '2026-01-01T00:00:00Z'
            }
          ]
        });
      }
      return json({ items: [] });
    },
    ['read', 'keys']
  );

  const { target } = mountWithState(BudgetIncreasesPage, undefined, { attach: true });
  await eventually(() => {
    expect(target.querySelector('.segment-badge')?.textContent).toContain('1');
    expect(findButton(target, 'New increase')).toBeDefined();
  });
});

it('keeps previous rows read only while the next page loads on both tabs', async () => {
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
      if (url.pathname === '/api/v1/budget-increase-requests')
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
      return json({ items: [] });
    },
    ['read', 'keys']
  );

  const { target } = mountWithState(BudgetIncreasesPage, undefined, { attach: true });

  // Pending request exists -> opens on Approval requests tab
  await eventually(() => {
    expect(findButton(target, 'Approve')?.disabled).toBe(false);
    expect(findButton(target, 'Decline')?.disabled).toBe(false);
  });
  findButton(target, 'Next')!.click();
  await eventually(() => {
    expect(findButton(target, 'Approve')?.disabled).toBe(true);
    expect(findButton(target, 'Decline')?.disabled).toBe(true);
  });

  // Switch to Direct grants tab and verify read-only state while next page loads
  selectTab(target, 'Direct grants');
  await eventually(() => expect(findButton(target, 'Revoke')?.disabled).toBe(false));
  findButton(target, 'Next')!.click();
  await eventually(() => expect(findButton(target, 'Revoke')?.disabled).toBe(true));
});

it('steps forward and back through budget increase and request pages on their respective tabs', async () => {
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
      if (url.pathname === '/api/v1/budget-increase-requests') {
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
      }
      return json({ items: [] });
    },
    ['read', 'keys']
  );

  const { target } = mountWithState(BudgetIncreasesPage, undefined, { attach: true });

  await eventually(() => expect(target.textContent).toContain('First request page'));
  expect(target.querySelector('nav[aria-label="Budget increase pages"]')).toBeNull();
  const requestsNav = target.querySelector<HTMLElement>('nav[aria-label="Budget increase request pages"]')!;
  expect(requestsNav).not.toBeNull();
  expect(findButton(requestsNav, 'Previous')?.disabled).toBe(true);
  expect(findButton(requestsNav, 'Next')?.disabled).toBe(false);

  findButton(requestsNav, 'Next')!.click();
  await eventually(() => {
    expect(target.textContent).toContain('Second request page');
    expect(requestsNav.textContent).toContain('Page 2');
    expect(findButton(requestsNav, 'Next')?.disabled).toBe(true);
  });

  findButton(requestsNav, 'Previous')!.click();
  await eventually(() => {
    expect(target.textContent).toContain('First request page');
    expect(requestsNav.textContent).toContain('Page 1');
  });

  selectTab(target, 'Direct grants');
  await eventually(() => expect(target.textContent).toContain('First increase page'));
  expect(target.querySelector('nav[aria-label="Budget increase request pages"]')).toBeNull();
  const increasesNav = target.querySelector<HTMLElement>('nav[aria-label="Budget increase pages"]')!;
  expect(increasesNav).not.toBeNull();

  findButton(increasesNav, 'Next')!.click();
  await eventually(() => {
    expect(target.textContent).toContain('Second increase page');
    expect(increasesNav.textContent).toContain('Page 2');
  });

  findButton(increasesNav, 'Previous')!.click();
  await eventually(() => {
    expect(target.textContent).toContain('First increase page');
    expect(increasesNav.textContent).toContain('Page 1');
  });
});

it('groups boundary options and populates the inline end-user digest picker with manual hash toggle', async () => {
  let submittedBody: Record<string, unknown> | null = null;
  serve(
    async (request) => {
      const url = new URL(request.url);
      if (request.method === 'POST' && url.pathname === '/api/v1/budget-increases') {
        submittedBody = (await request.json()) as Record<string, unknown>;
        return json({ expires_at: '2099-01-01T00:00:00Z' }, 201);
      }
      if (url.pathname === '/api/v1/api-keys') {
        return json({ items: [{ id: 'key-1', name: 'support-bot-prod' }] });
      }
      if (url.pathname === '/api/v1/usage/breakdown') {
        expect(url.searchParams.get('dimension')).toBe('end_user');
        expect(url.searchParams.get('api_key_id')).toBe('key-1');
        return json({
          coverage: { has_data: true },
          items: [
            { dimension: 'unidentified', estimated_cost: '99.00', currency: 'USD', request_count: 10 },
            { dimension: SAMPLE_DIGEST_A, estimated_cost: '42.10', currency: 'USD', request_count: 12 },
            { dimension: SAMPLE_DIGEST_B, estimated_cost: '19.40', currency: 'USD', request_count: 5 }
          ]
        });
      }
      return json({ items: [] });
    },
    ['read', 'keys', 'usage']
  );

  mountWithState(BudgetIncreasesPage, undefined, { attach: true });
  const { dialog, input, select } = await openDialog('New increase');

  // Verify grouped optgroups
  const optgroups = [...select('Budget boundary').querySelectorAll('optgroup')].map((group) => group.label);
  expect(optgroups).toEqual(['Core scopes', 'Fine-grained scopes']);

  setFieldValue(select('Budget boundary'), 'key_end_user', 'change');
  setFieldValue(input('API key'), 'key-1');

  // Inline EntityPicker populates truncated hashes with recent spend and excludes unidentified
  await eventually(() => {
    const digestControl = input('End-user hash');
    expect(digestControl.getAttribute('role')).toBe('combobox');
  });
  const digestControl = input('End-user hash');
  digestControl.focus();
  await eventually(() => {
    const listboxId = digestControl.getAttribute('aria-controls');
    expect(listboxId).toBeTruthy();
    const listbox = dialog.querySelector(`#${CSS.escape(listboxId!)}`)!;
    const options = [...listbox.querySelectorAll('[role="option"]')].map((el) => el.textContent?.trim());
    expect(options).toHaveLength(2);
    expect(options[0]).toContain('a4f91c8e…39d2');
    expect(options[0]).toContain('$42.10');
    expect(options[1]).toContain('7c12be04…88a1');
    expect(options[1]).toContain('$19.40');
  });

  // Toggle manual hash mode and verify isSha256Hex validation still applies
  findButton(dialog, 'Paste a 64-character hash manually')!.click();
  await eventually(() => expect(input('End-user hash').getAttribute('role')).toBeNull());
  setFieldValue(input('End-user hash'), 'not-a-hex-digest');
  setFieldValue(input('Additional USD'), '100');
  setFieldValue(input('Reason'), 'Incident mitigation');
  submitForm(dialog);
  await eventually(() => expect(reportedError(input('End-user hash'))).toBe('Enter a 64-character hex end-user hash.'));

  // Switch back to picker, select observed digest, and submit
  findButton(dialog, 'Choose from list')!.click();
  await eventually(() => expect(input('End-user hash').getAttribute('role')).toBe('combobox'));
  const pickerInput = input('End-user hash');
  pickerInput.click();
  await eventually(() => {
    const listboxId = pickerInput.getAttribute('aria-controls');
    expect(listboxId).toBeTruthy();
    expect(dialog.querySelectorAll(`#${CSS.escape(listboxId!)} [role="option"]`).length).toBe(2);
  });
  const listboxId = pickerInput.getAttribute('aria-controls')!;
  (dialog.querySelectorAll(`#${CSS.escape(listboxId)} [role="option"]`)[0] as HTMLElement).click();
  submitForm(dialog);

  await eventually(() => expect(document.querySelector('dialog')).toBeNull());
  expect(submittedBody).toMatchObject({
    target: { kind: 'key_end_user', id: 'key-1', end_user_digest: SAMPLE_DIGEST_A },
    amount: '100',
    reason: 'Incident mitigation'
  });
});

it('falls back to manual end-user digest input when usage permission is absent or no digests exist', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/usage/breakdown') {
        return json({ coverage: { has_data: false }, items: [] });
      }
      return json({ items: [] });
    },
    ['read', 'keys'] // no 'usage' permission
  );

  mountWithState(BudgetIncreasesPage, undefined, { attach: true });
  const { input, select } = await openDialog('New increase');
  setFieldValue(select('Budget boundary'), 'project_end_user', 'change');
  setFieldValue(input('Project'), 'proj-1');

  await eventually(() => {
    const digestInput = input('End-user hash');
    expect(digestInput.getAttribute('role')).toBeNull();
  });
});

it('populates inline attribution label and value pickers from project budgets and policy and validates custom entries', async () => {
  let submittedBody: Record<string, unknown> | null = null;
  serve(
    async (request) => {
      const url = new URL(request.url);
      if (request.method === 'POST' && url.pathname === '/api/v1/budget-increases') {
        submittedBody = (await request.json()) as Record<string, unknown>;
        return json({ expires_at: '2099-01-01T00:00:00Z' }, 201);
      }
      if (url.pathname === '/api/v1/projects/proj-1/attribution-budgets') {
        return json({
          etag: 'etag-1',
          budgets: { team: { support: { daily_cost_limit: '100', cost_basis: 'cost' } } },
          usage: {
            team: {
              support: {
                daily: { accrued: '42.10', window_ends_at: '2026-12-28T00:00:00Z' },
                weekly: { accrued: '120.00', window_ends_at: '2027-01-01T00:00:00Z' },
                monthly: { accrued: '350.00', window_ends_at: '2027-01-01T00:00:00Z' },
                unpriced_attempts: 0
              }
            }
          }
        });
      }
      if (url.pathname === '/api/v1/projects/proj-1/attribution-policy') {
        return json({
          etag: 'etag-2',
          policy: { required_attribution_keys: ['env'], attribution_defaults: { env: 'prod' } }
        });
      }
      return json({ items: [] });
    },
    ['read', 'keys']
  );

  mountWithState(BudgetIncreasesPage, undefined, { attach: true });
  const { dialog, input, select } = await openDialog('New increase');

  setFieldValue(select('Budget boundary'), 'attribution', 'change');
  setFieldValue(input('Project'), 'proj-1');

  await eventually(() => expect(input('Attribution label').getAttribute('role')).toBe('combobox'));
  input('Attribution label').focus();
  await eventually(() => {
    const labelOptions = [...dialog.querySelectorAll('[role="option"]')].map((el) => el.textContent?.trim());
    expect(labelOptions.some((text) => text?.includes('env'))).toBe(true);
    expect(labelOptions.some((text) => text?.includes('team'))).toBe(true);
  });

  // Select 'team' label and verify value picker includes accrued spend context
  const teamOption = [...dialog.querySelectorAll<HTMLElement>('[role="option"]')].find((el) =>
    el.textContent?.includes('team')
  );
  teamOption!.click();

  await eventually(() => expect(input('Attribution value').getAttribute('role')).toBe('combobox'));
  input('Attribution value').focus();
  await eventually(() => {
    const valueOptions = [...dialog.querySelectorAll('[role="option"]')].map((el) => el.textContent?.trim());
    expect(valueOptions[0]).toContain('support');
    expect(valueOptions[0]).toContain('$42.10 today');
  });

  // Verify custom invalid attribution value (>256 chars) is rejected by validAttributionValue
  setFieldValue(input('Attribution value'), 'x'.repeat(257));
  setFieldValue(input('Additional USD'), '75');
  setFieldValue(input('Reason'), 'Support burst');
  submitForm(dialog);
  await eventually(() => expect(reportedError(input('Attribution value'))).toBe('Enter a valid attribution value.'));

  // Pick a valid custom attribution value and submit
  setFieldValue(input('Attribution value'), 'enterprise-tier');
  submitForm(dialog);
  await eventually(() => expect(document.querySelector('dialog')).toBeNull());
  expect(submittedBody).toMatchObject({
    target: { kind: 'attribution', id: 'proj-1', label: 'team', value: 'enterprise-tier' },
    amount: '75',
    reason: 'Support burst'
  });
});

it('falls back to free-text attribution inputs when project has no configured attribution budgets or policy', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/projects/proj-empty/attribution-budgets') {
        return json({ etag: 'etag-1', budgets: {}, usage: {} });
      }
      if (url.pathname === '/api/v1/projects/proj-empty/attribution-policy') {
        return json({ etag: 'etag-2', policy: null });
      }
      return json({ items: [] });
    },
    ['read', 'keys']
  );

  mountWithState(BudgetIncreasesPage, undefined, { attach: true });
  const { input, select } = await openDialog('New increase');
  setFieldValue(select('Budget boundary'), 'attribution', 'change');
  setFieldValue(input('Project'), 'proj-empty');

  await eventually(() => {
    expect(input('Attribution label').getAttribute('role')).toBeNull();
    expect(input('Attribution value').getAttribute('role')).toBeNull();
  });
});
