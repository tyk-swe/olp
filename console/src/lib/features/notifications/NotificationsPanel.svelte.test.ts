import { describe, expect, it, vi } from 'vitest';
import { json, routes, serve, validationProblem as fieldProblem } from '#lib/session/test/transport.js';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { visibleLabel } from '#test/a11y.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue } from '#test/mount.js';
import NotificationDeliveries from './NotificationDeliveries.svelte';
import NotificationDestinations from './NotificationDestinations.svelte';
import NotificationRules from './NotificationRules.svelte';
import NotificationsPanel from './NotificationsPanel.svelte';
import { makeDelivery, makeDestination, makeRule } from './test/fixtures';

const destination = makeDestination();
const rule = makeRule();
const delivery = makeDelivery();

const validationProblem = (field: string, message: string) => fieldProblem({ [field]: message }, message);

function renderDeliveries() {
  const { target } = mountWithState(NotificationDeliveries);
  return { target, button: (label: string) => findButton(target, label) };
}

describe('saved row edits', () => {
  const props = { canManage: true, installationWide: true, canDelete: false };
  const input = (target: ParentNode, label: string) => findControl(target, label, HTMLInputElement);
  const edit = async (target: ParentNode) => {
    const button = await eventually(() => {
      const found = findButton(target, 'Edit');
      expect(found).toBeDefined();
      return found!;
    });
    button.click();
    await eventually(() => expect(findButton(target, 'Save')).toBeDefined());
  };

  it('shows the budget threshold before and during an inline edit', async () => {
    const thresholdRule = {
      ...rule,
      event: 'budget.threshold',
      subject_id: 'key-id',
      subject_kind: 'api_key',
      window_kind: 'day',
      threshold_percent: 75
    };
    serve(
      routes({
        'GET /api/v1/notifications/rules': { items: [thresholdRule] },
        'GET /api/v1/notifications/destinations': { items: [destination] }
      }),
      ['read', 'keys', 'settings']
    );
    const { target } = mountWithState(NotificationRules, props);
    await eventually(() => expect(target.textContent).toContain('75%'));
    await edit(target);
    expect(target.textContent).toContain('75%');
  });

  it('reports a refused rule edit at the inputs that hold it', async () => {
    const writes = vi.fn<(request: Request) => void>();
    const errorRateRule = {
      ...rule,
      event: 'provider.error_rate',
      configuration: {
        threshold: 0.5,
        recovery_threshold: 0.2,
        window_seconds: 300,
        minimum_samples: 10,
        cooldown_seconds: 600
      }
    };
    serve(
      routes({
        'PATCH /api/v1/notifications/rules/rule-id': (request) => {
          writes(request);
          return validationProblem('name', 'A rule with this name already exists.');
        },
        'GET /api/v1/notifications/rules': { items: [errorRateRule] },
        'GET /api/v1/notifications/destinations': { items: [destination] }
      }),
      ['read', 'keys', 'settings']
    );
    const { target } = mountWithState(NotificationRules, props, { attach: true });
    await edit(target);
    const windowInput = input(target, 'Window seconds');
    const samples = input(target, 'Minimum samples');

    setFieldValue(windowInput, 'soon');
    setFieldValue(samples, 'few');
    findButton(target, 'Save')?.click();
    await eventually(() => expect(document.activeElement).toBe(windowInput));
    expect(reportedError(windowInput)).toBe('Window seconds must be a whole number.');
    expect(reportedError(samples)).toBe('Minimum samples must be a whole number.');
    expect(writes).not.toHaveBeenCalled();

    setFieldValue(windowInput, '300');
    setFieldValue(samples, '10');
    findButton(target, 'Save')?.click();
    const name = input(target, 'Rule name');
    await eventually(() => expect(reportedError(name)).toBe('A rule with this name already exists.'));
    await eventually(() => expect(document.activeElement).toBe(name));
    expect(reportedError(windowInput)).toBeUndefined();
    expect(target.querySelectorAll('[role="alert"]')).toHaveLength(1);
    expect(target.querySelector('[role="alert"].field-error')).not.toBeNull();
  });

  it('reports a refused destination edit at the inputs that hold it', async () => {
    const writes = vi.fn<(request: Request) => void>();
    serve(
      routes({
        'PATCH /api/v1/notifications/destinations/destination-id': (request) => {
          writes(request);
          return validationProblem('url', 'Use a public HTTPS address.');
        },
        'GET /api/v1/notifications/destinations': { items: [{ ...destination, type: 'email' }] }
      }),
      ['read', 'keys', 'settings']
    );
    const { target } = mountWithState(NotificationDestinations, props, { attach: true });
    await edit(target);
    const secret = input(target, 'Replacement secret');
    const url = input(target, 'Destination URL');

    setFieldValue(secret, '{"username":"olive"}');
    findButton(target, 'Save')?.click();
    await eventually(() => expect(document.activeElement).toBe(secret));
    expect(reportedError(secret)).toBe('SMTP credentials must contain a username and password.');
    expect(writes).not.toHaveBeenCalled();

    setFieldValue(secret, '');
    findButton(target, 'Save')?.click();
    await eventually(() => expect(reportedError(url)).toBe('Use a public HTTPS address.'));
    await eventually(() => expect(document.activeElement).toBe(url));
    expect(reportedError(secret)).toBeUndefined();
    expect(target.querySelectorAll('[role="alert"]')).toHaveLength(1);
    expect(target.querySelector('[role="alert"].field-error')).not.toBeNull();
  });

  it('associates visible labels with every inline email destination edit control', async () => {
    serve(routes({ 'GET /api/v1/notifications/destinations': { items: [{ ...destination, type: 'email' }] } }), [
      'read',
      'keys',
      'settings'
    ]);
    const { target } = mountWithState(NotificationDestinations, props, { attach: true });
    await edit(target);

    for (const label of [
      'Destination name',
      'Destination URL',
      'Replacement secret',
      'From address',
      'Subject prefix',
      'CA certificate'
    ]) {
      const control = findControl(target, label, HTMLInputElement);
      expect(control.id).not.toBe('');
      expect(control.hasAttribute('aria-label')).toBe(false);
    }
    const toAddresses = findControl(target, 'To addresses (one per line)', HTMLTextAreaElement);
    expect(toAddresses.id).not.toBe('');
    expect(toAddresses.hasAttribute('aria-label')).toBe(false);
  });

  it.each([
    { event: 'route.latency', selectLabel: 'Metric' },
    { event: 'report.spend', selectLabel: 'Period' }
  ] as const)('associates visible labels with inline $event rule selects', async ({ event, selectLabel }) => {
    serve(
      routes({
        'GET /api/v1/notifications/rules': { items: [{ ...rule, event }] },
        'GET /api/v1/notifications/destinations': { items: [destination] }
      }),
      ['read', 'keys', 'settings']
    );
    const { target } = mountWithState(NotificationRules, props, { attach: true });
    await edit(target);

    expect(findControl(target, 'Rule name', HTMLInputElement).hasAttribute('aria-label')).toBe(false);
    const select = findControl(target, selectLabel, HTMLSelectElement);
    expect(select.id).not.toBe('');
    expect(select.hasAttribute('aria-label')).toBe(false);
    const destinationSelect = findControl(target, 'Destination', HTMLSelectElement);
    expect(destinationSelect.id).not.toBe('');
    expect(destinationSelect.hasAttribute('aria-label')).toBe(false);
  });
});

describe('notification delivery history', () => {
  it('can retry a failed page and go back from the last page', async () => {
    const olderPage = vi
      .fn(() => json({ items: [{ ...delivery, rule_name: 'Older delivery' }] }))
      .mockReturnValueOnce(json({ title: 'Unavailable', status: 503 }, 503));
    serve((request) =>
      new URL(request.url).searchParams.get('cursor') === 'older-page'
        ? olderPage()
        : json({ items: [delivery], next_cursor: 'older-page' })
    );
    const { target, button } = renderDeliveries();

    await eventually(() => expect(button('Next')?.disabled).toBe(false));
    button('Next')?.click();
    await eventually(() =>
      expect(target.querySelector('[role="alert"]')?.textContent).toContain('Deliveries are unavailable.')
    );
    expect(button('Previous')?.disabled).toBe(false);
    expect(button('Next')?.disabled).toBe(true);

    button('Retry')?.click();
    await eventually(() => expect(target.textContent).toContain('Older delivery'));
    expect(button('Next')?.disabled).toBe(true);
    expect(button('Previous')?.disabled).toBe(false);
    button('Previous')?.click();
    await eventually(() => expect(target.textContent).toContain(delivery.rule_name));
    expect(target.textContent).not.toContain('Older delivery');
  });
});

describe.each([
  { view: 'destinations', deletion: 'Delete destination' },
  { view: 'rules', deletion: 'Delete rule' }
] as const)('notification $view actions', ({ view, deletion }) => {
  it.each(['assigned', 'global'] as const)('honors %s access', async (scope) => {
    const installation = scope === 'global';
    const projectDestination = makeDestination({
      id: 'project-destination',
      name: 'Project alerts',
      project_id: 'project-id',
      project_name: 'Project'
    });
    const projectRule = makeRule({
      id: 'project-rule',
      name: 'Project monitor',
      event: 'key.expiring',
      destination_id: projectDestination.id,
      destination_name: projectDestination.name,
      project_id: projectDestination.project_id,
      project_name: projectDestination.project_name
    });
    const toggle = Promise.withResolvers<Response>();
    serve(
      routes({
        'PATCH /api/v1/notifications/*/*': () => toggle.promise,
        'GET /api/v1/notifications/destinations': { items: [destination, projectDestination] },
        'GET /api/v1/notifications/rules': { items: [rule, projectRule] }
      })
    );
    authLifecycle.establishSession({
      user: {
        id: 'user-id',
        email: 'user@example.test',
        display_name: 'User',
        role: installation ? 'owner' : 'developer',
        access_scope: scope,
        operations: installation ? ['read', 'keys', 'settings'] : ['read', 'keys']
      },
      csrf_token: 'fixture-csrf'
    });
    const { target } = mountWithState(NotificationsPanel, { view }, { attach: true });
    const rowButtons = (name: string) => {
      const row = [...target.querySelectorAll('tr')].find((row) => row.textContent?.includes(name));
      expect(row).toBeDefined();
      return [...(row?.querySelectorAll('button') ?? [])];
    };
    const rowActions = (name: string) => rowButtons(name).map((button) => visibleLabel(button));
    const actions = ['Edit', 'Disable', deletion];
    const [globalRow, projectRow] = view === 'destinations' ? [destination, projectDestination] : [rule, projectRule];

    await eventually(() => {
      expect(rowActions(projectRow.name)).toEqual(expect.arrayContaining(actions));
      const globalActions = rowActions(globalRow.name);
      expect(actions.filter((action) => globalActions.includes(action))).toEqual(installation ? actions : []);
    });
    if (installation) {
      const disable = (name: string) => rowButtons(name).find((button) => visibleLabel(button) === 'Disable');
      disable(globalRow.name)?.click();
      await eventually(() => expect(disable(projectRow.name)?.disabled).toBe(true));
      toggle.resolve(json({ ...globalRow, enabled: false }));
      await eventually(() => expect(disable(projectRow.name)?.disabled).toBe(false));
    }
  });
});

it('allows creating budget.threshold rules for installation, organization, and project budgets', async () => {
  const created = vi.fn();
  serve(
    routes({
      'GET /api/v1/notifications/rules': { items: [] },
      'GET /api/v1/notifications/destinations': { items: [destination] },
      'GET /api/v1/api-keys': { items: [] },
      'GET /api/v1/budget-groups': { items: [] },
      'GET /api/v1/budgets/installation': {
        subject_id: 'inst-subject-id',
        policy: null,
        etag: 'inst-etag',
        usage: { daily: { accrued: '0' }, weekly: { accrued: '0' }, monthly: { accrued: '0' }, unpriced_attempts: 0 }
      },
      'POST /api/v1/notifications/rules': async (request) => {
        const body = await request.json();
        created(body);
        return json({ ...rule, ...body, id: 'created-rule' }, 201);
      }
    }),
    ['read', 'keys', 'settings']
  );

  const { target } = mountWithState(
    NotificationRules,
    { canManage: true, installationWide: true, canDelete: false },
    { attach: true }
  );
  const newRuleButton = await eventually(() => {
    const button = findButton(target, 'New rule');
    expect(button).toBeDefined();
    return button!;
  });
  newRuleButton.click();

  const subjectSelect = await eventually(() => {
    const select = [...document.querySelectorAll<HTMLSelectElement>('dialog select')].find((el) =>
      el.querySelector('option[value="installation"]')
    );
    expect(select).toBeDefined();
    return select!;
  });
  expect(subjectSelect.querySelector('option[value="organization"]')).not.toBeNull();
  expect(subjectSelect.querySelector('option[value="project"]')).not.toBeNull();

  setFieldValue(subjectSelect, 'installation', 'change');
  await eventually(() => {
    const instSelect = [...document.querySelectorAll<HTMLSelectElement>('dialog select')].find((el) =>
      el.querySelector('option[value="inst-subject-id"]')
    );
    expect(instSelect?.value).toBe('inst-subject-id');
  });

  const nameInput = document.querySelector<HTMLInputElement>('dialog input[required]')!;
  setFieldValue(nameInput, 'Installation 80% alert');
  const destSelect = [...document.querySelectorAll<HTMLSelectElement>('dialog select')].find((el) =>
    el.querySelector(`option[value="${destination.id}"]`)
  )!;
  setFieldValue(destSelect, destination.id, 'change');

  const createButton = findButton(document, 'Create rule')!;
  await eventually(() => expect(createButton.disabled).toBe(false));
  createButton.click();

  await eventually(() => expect(created).toHaveBeenCalledOnce());
  expect(created.mock.calls[0][0]).toMatchObject({
    name: 'Installation 80% alert',
    event: 'budget.threshold',
    project_id: null,
    subject_kind: 'installation',
    subject_id: 'inst-subject-id',
    destination_id: destination.id
  });
});

describe('notification entity links', () => {
  it('links project, subject, and destination in NotificationRules when authorized', async () => {
    const linkedRule = makeRule({
      id: 'rule-linked',
      name: 'Budget alert',
      event: 'budget.threshold',
      project_id: 'proj-1',
      project_name: 'Payments',
      subject_kind: 'api_key',
      subject_id: 'key-1',
      subject_name: 'Checkout key',
      destination_id: 'dest-1',
      destination_name: 'Ops Slack',
      window_kind: 'day',
      threshold_percent: 80
    });
    serve(
      routes({
        'GET /api/v1/notifications/rules': { items: [linkedRule] },
        'GET /api/v1/notifications/destinations': { items: [destination] },
        'GET /api/v1/api-keys': { items: [] },
        'GET /api/v1/budget-groups': { items: [] }
      }),
      ['read', 'keys', 'settings']
    );
    const { target } = mountWithState(NotificationRules, { canManage: true, installationWide: true, canDelete: false });
    await eventually(() => expect(target.textContent).toContain('Budget alert'));

    const linkFor = (label: string) =>
      [...target.querySelectorAll('a')].find((anchor) => anchor.textContent?.trim() === label);
    expect(linkFor('Payments')?.getAttribute('href')).toBe('/projects/proj-1');
    expect(linkFor('Checkout key')?.getAttribute('href')).toBe('/keys/key-1');
    expect(linkFor('Ops Slack')?.getAttribute('href')).toBe('/notifications/destinations');
  });

  it('links rule, API key, and provider in NotificationDeliveries and gates by role', async () => {
    const keyDelivery = makeDelivery({
      id: 'del-key',
      rule_id: 'rule-1',
      rule_name: 'Key expiry monitor',
      event: 'key.expiring',
      api_key_id: 'key-42',
      api_key_name: 'Billing key',
      reason: 'expiry'
    });
    const providerDelivery = makeDelivery({
      id: 'del-prov',
      rule_id: 'rule-2',
      rule_name: 'Grant monitor',
      event: 'provider.grant.lapsed',
      provider_id: 'prov-7',
      provider_name: 'Anthropic Prod',
      credential_version: 3
    });
    serve(routes({ 'GET /api/v1/notifications/deliveries': { items: [keyDelivery, providerDelivery] } }), [
      'read',
      'keys',
      'settings'
    ]);
    const { target } = renderDeliveries();
    await eventually(() => expect(target.textContent).toContain('Key expiry monitor'));

    const linkFor = (label: string) =>
      [...target.querySelectorAll('a')].find((anchor) => anchor.textContent?.trim() === label);
    expect(linkFor('Key expiry monitor')?.getAttribute('href')).toBe('/notifications/rules');
    expect(linkFor('Billing key')?.getAttribute('href')).toBe('/keys/key-42');
    expect(linkFor('Anthropic Prod')?.getAttribute('href')).toBe('/providers/prov-7');

    // Restricted user without read/keys/settings sees plain text
    serve(routes({ 'GET /api/v1/notifications/deliveries': { items: [keyDelivery] } }), []);
    const { target: restricted } = renderDeliveries();
    await eventually(() => expect(restricted.textContent).toContain('Key expiry monitor'));
    expect(restricted.querySelectorAll('a')).toHaveLength(0);
  });
});
