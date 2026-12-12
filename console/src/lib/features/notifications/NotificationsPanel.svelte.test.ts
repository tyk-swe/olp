import { describe, expect, it, vi } from 'vitest';
import { json, problem, route, routes, serve } from '#lib/session/test/transport.js';
import { authLifecycle } from '#lib/session/lifecycle.js';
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
import NotificationDeliveries from './NotificationDeliveries.svelte';
import NotificationDestinations from './NotificationDestinations.svelte';
import NotificationDestinationTest from './NotificationDestinationTest.svelte';
import NotificationRules from './NotificationRules.svelte';
import NotificationsPanel from './NotificationsPanel.svelte';
import RuleSilenceEditor from './RuleSilenceEditor.svelte';
import { notificationDelivery, notificationDestination, notificationRule } from './test/fixtures';

const destination = notificationDestination();
const rule = notificationRule();
const delivery = notificationDelivery();

function validationProblem(field: string, message: string) {
  return json(
    {
      title: 'Validation failed',
      status: 422,
      detail: message,
      errors: { [field]: [{ code: 'validation_failed', message }] }
    },
    422
  );
}

function renderDeliveries() {
  const { target } = mountWithState(NotificationDeliveries, undefined, {
    configureClient: (client) => client.setDefaultOptions({ queries: { retry: false } })
  });
  return { target, button: (label: string) => findButton(target, label) };
}

describe('saved destination test', () => {
  it('checks and retries an unanswered action without starting a new test', async () => {
    const send = vi
      .fn<(action: string) => Response>()
      .mockImplementationOnce(() => json({ status: 504 }, 504))
      .mockImplementationOnce(() => json({ id: 'test-id', status: 'unconfirmed', failure: 'timeout' }))
      .mockImplementationOnce(() => json({ id: 'new-test-id', status: 'delivered' }));
    const read = vi.fn((action: string) => {
      expect(action).toBe(send.mock.calls[0][0]);
      return problem(404, 'Missing test');
    });
    serve(
      routes({
        'POST /api/v1/notifications/destinations/destination-id/tests/*': (_request, [action]) => send(action),
        'GET /api/v1/notifications/destinations/destination-id/tests/*': (_request, [action]) => read(action)
      })
    );
    const { target } = mountWithState(NotificationDestinationTest, { destination }, { attach: true });
    const click = async (label: string, inDialog = true) => {
      const button = await eventually(() => {
        const scope = inDialog ? target.querySelector('dialog') : target;
        const found = scope ? findButton(scope, label) : undefined;
        expect(found?.disabled).toBe(false);
        return found;
      });
      button?.click();
      return button;
    };

    await click('Send test', false);
    expect(send).not.toHaveBeenCalled();
    const confirm = await click('Send test');
    confirm?.click();
    await eventually(() => expect(target.textContent).toContain('Result pending.'));
    await click('Refresh status');
    await click('Retry same test');
    await eventually(() =>
      expect(target.textContent).toContain('Delivery unconfirmed. The receiver may have accepted the test.')
    );
    expect(send).toHaveBeenCalledTimes(2);
    expect(send.mock.calls[1]).toEqual(send.mock.calls[0]);

    await click('Start a new test');
    expect(send).toHaveBeenCalledTimes(2);
    await click('Send test');
    await eventually(() => expect(target.textContent).toContain('Test delivered.'));
    expect(send).toHaveBeenCalledTimes(3);
    expect(send.mock.calls[2]).not.toEqual(send.mock.calls[0]);
  });
});

describe('rule silence', () => {
  it('reports a bad window on its inputs, whether the console or the API refuses it', async () => {
    const writes = vi.fn<(request: Request) => void>();
    serve(
      (request) => {
        writes(request);
        return validationProblem('silence', 'End must be after the start and in the future.');
      },
      ['settings']
    );
    const { target } = mountWithState(RuleSilenceEditor, { rule, disabled: false, saved: vi.fn() }, { attach: true });
    const start = findControl(target, 'Start (UTC)');
    const end = findControl(target, 'End (UTC)');

    submitForm(target);
    expect(reportedError(start)).toBe('Enter a start time.');
    expect(reportedError(end)).toBe('Enter an end time.');

    setFieldValue(start, '2001-01-02T10:00');
    setFieldValue(end, '2001-01-02T09:00');
    submitForm(target);
    expect(reportedError(start)).toBeUndefined();
    expect(reportedError(end)).toBe('Enter an end time after the start time.');
    expect(writes).not.toHaveBeenCalled();

    setFieldValue(end, '2001-01-02T11:00');
    submitForm(target);
    await eventually(() => expect(reportedError(end)).toBe('End must be after the start and in the future.'));
    await eventually(() => expect(document.activeElement).toBe(end));
    expect(target.querySelector('[role="alert"]')).toBeNull();
    expect(await writes.mock.calls[0][0].json()).toEqual({
      silence: { starts_at: '2001-01-02T10:00:00.000Z', ends_at: '2001-01-02T11:00:00.000Z' }
    });
  });
});

it('explains the completed UTC period instead of incident behavior for a new spend report', () => {
  serve(routes({}), ['read', 'keys', 'settings']);
  const { target } = mountWithState(NotificationsPanel, { view: 'rules' }, { attach: true });
  clickButton(target, 'New rule');
  const event = findControl(target, 'Event', HTMLSelectElement);
  setFieldValue(event, 'report.spend');

  const hint = document.getElementById(event.getAttribute('aria-describedby') ?? '')?.textContent;
  expect(hint).toContain('last complete UTC day, week, or month');
  expect(hint).not.toMatch(/incident|recover|cooldown/i);
});

describe('saved row edits', () => {
  const props = { canManage: true, installationWide: true, canDelete: false };
  const input = (target: ParentNode, label: string) =>
    target.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`)!;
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

  it('disables silence edits until the saved webhook is selected again', async () => {
    const webhook = notificationDestination({ project_id: 'project-id' });
    const backup = { ...webhook, id: 'backup', name: 'Backup' };
    const latency = notificationRule({ event: 'route.latency', project_id: webhook.project_id });
    serve(
      routes({
        'GET /api/v1/notifications/rules': { items: [latency] },
        'GET /api/v1/notifications/destinations': { items: [webhook, backup] }
      }),
      ['read', 'keys', 'settings']
    );
    const { target } = mountWithState(NotificationRules, props);
    await edit(target);
    const select = target.querySelector<HTMLSelectElement>('select[aria-label="Destination"]')!;
    setFieldValue(findControl(target, 'Start (UTC)'), '2030-01-02T10:00');

    setFieldValue(select, backup.id);
    expect(findButton(target, 'Schedule silence')?.disabled).toBe(true);
    expect(findButton(target, 'Save')?.disabled).toBe(false);

    setFieldValue(select, webhook.id);
    expect(findButton(target, 'Schedule silence')?.disabled).toBe(false);
    expect(findControl(target, 'Start (UTC)').value).toBe('2030-01-02T10:00');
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
    expect(target.querySelector('[role="alert"]')).toBeNull();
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
    expect(target.querySelector('[role="alert"]')).toBeNull();
  });
});

describe('notification delivery history', () => {
  it('shows one page at a time even when the history exceeds 10,000 deliveries', async () => {
    const total = 10_001;
    const requestPage = vi.fn((request: Request) => {
      route(request, 'GET', '/api/v1/notifications/deliveries');
      const query = new URL(request.url).searchParams;
      const cursor = query.get('cursor');
      const offset = cursor ? Number(cursor.replace('after:', '')) : 0;
      const length = Math.min(Number(query.get('limit')), total - offset);
      const items = Array.from({ length }, (_, index) => {
        const number = total - offset - index;
        return { ...delivery, id: `id-${number}`, rule_name: `Delivery ${number}` };
      });
      return json({ items, next_cursor: offset + length < total ? `after:${offset + length}` : null });
    });
    serve(requestPage);
    const { target, button } = renderDeliveries();
    const names = () => [...target.querySelectorAll('tbody td:first-child')].map((cell) => cell.textContent);

    await eventually(() => expect(names()[0]).toBe('Delivery 10001'));
    expect(requestPage).toHaveBeenCalledTimes(1);
    expect(names()).toHaveLength(50);
    expect(button('Previous')?.disabled).toBe(true);
    expect(button('Next')?.disabled).toBe(false);

    button('Next')?.click();
    await eventually(() => expect(names()[0]).toBe('Delivery 9951'));
    expect(requestPage).toHaveBeenCalledTimes(2);
    expect(names()).toHaveLength(50);
    expect(target.textContent).toContain('Page 2');
    expect(button('Previous')?.disabled).toBe(false);

    button('Previous')?.click();
    await eventually(() => expect(names()[0]).toBe('Delivery 10001'));
    expect(target.textContent).toContain('Page 1');
  });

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

  it('keeps deliveries on screen without paging on from them while the next page loads', async () => {
    const olderPage = Promise.withResolvers<Response>();
    serve((request) =>
      new URL(request.url).searchParams.get('cursor') === 'older-page'
        ? olderPage.promise
        : json({ items: [delivery], next_cursor: 'older-page' })
    );
    const { target, button } = renderDeliveries();

    await eventually(() => expect(button('Next')?.disabled).toBe(false));
    button('Next')?.click();
    await eventually(() => expect(target.textContent).toContain('Page 2'));
    expect(target.textContent).toContain(delivery.rule_name);
    expect(button('Next')?.disabled).toBe(true);

    olderPage.resolve(json({ items: [{ ...delivery, rule_name: 'Older delivery' }] }));
    await eventually(() => expect(target.textContent).toContain('Older delivery'));
    expect(target.textContent).not.toContain(delivery.rule_name);
  });
});

describe.each([
  { view: 'destinations', deletion: 'Delete destination' },
  { view: 'rules', deletion: 'Delete rule' }
] as const)('notification $view actions', ({ view, deletion }) => {
  it.each(['assigned', 'global'] as const)('honors %s access', async (scope) => {
    const installation = scope === 'global';
    const projectDestination = notificationDestination({
      id: 'project-destination',
      name: 'Project alerts',
      project_id: 'project-id',
      project_name: 'Project'
    });
    const projectRule = notificationRule({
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
    const rowActions = (name: string) => rowButtons(name).map((button) => button.textContent?.trim());
    const actions = ['Edit', 'Disable', deletion];
    const [globalRow, projectRow] = view === 'destinations' ? [destination, projectDestination] : [rule, projectRule];

    await eventually(() => {
      expect(rowActions(projectRow.name)).toEqual(expect.arrayContaining(actions));
      const globalActions = rowActions(globalRow.name);
      expect(actions.filter((action) => globalActions.includes(action))).toEqual(installation ? actions : []);
    });
    if (installation) {
      const disable = (name: string) => rowButtons(name).find((button) => button.textContent?.trim() === 'Disable');
      disable(globalRow.name)?.click();
      await eventually(() => expect(disable(projectRow.name)?.disabled).toBe(true));
      toggle.resolve(json({ ...globalRow, enabled: false }));
      await eventually(() => expect(disable(projectRow.name)?.disabled).toBe(false));
    }
  });
});
