import { describe, expect, it, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import AlertBell from './AlertBell.svelte';
import AlertFindings from './AlertFindings.svelte';
import NotificationRules from './NotificationRules.svelte';
import { makeAlertFinding, makeRule } from './test/fixtures';

describe('AlertFindings inbox', () => {
  it('renders open findings with structured evidence, deep links, and triage actions', async () => {
    const finding = makeAlertFinding();
    const patched = vi.fn<(status: string, ifMatch: string | null) => void>();

    serve(
      routes({
        'GET /api/v1/notifications/alerts': (request) => {
          const status = new URL(request.url).searchParams.get('status');
          if (status === 'resolved') {
            return json({
              items: [
                makeAlertFinding({
                  id: 'finding-2',
                  status: 'resolved',
                  triaged_by: 'user-1',
                  triaged_by_email: 'ops@example.test',
                  triaged_at: '2026-03-01T12:10:00Z'
                })
              ]
            });
          }
          return json({ items: [finding] });
        },
        'PATCH /api/v1/notifications/alerts/finding-1': async (request) => {
          const body = (await request.json()) as { status: string };
          patched(body.status, request.headers.get('If-Match'));
          return json({ ...finding, status: body.status, etag: 'next-etag' });
        }
      }),
      ['read', 'keys', 'settings']
    );

    const { target } = mountWithState(AlertFindings, { canTriage: true, installationWide: true });
    await eventually(() => expect(target.textContent).toContain('checkout-gpt4'));

    expect(target.textContent).toContain('1420 ms (threshold 1000 ms)');
    expect(target.textContent).toContain('Payments');

    const routeLink = [...target.querySelectorAll('a')].find((a) => a.textContent?.trim() === 'checkout-gpt4');
    expect(routeLink?.getAttribute('href')).toBe('/routes/route-1');

    const resolveButton = findButton(target, 'Resolve');
    expect(resolveButton).toBeDefined();
    resolveButton!.click();

    await eventually(() => expect(patched).toHaveBeenCalledWith('resolved', `"${finding.etag}"`));

    const statusSelect = findControl(target, 'Status', HTMLSelectElement);
    setFieldValue(statusSelect, 'resolved', 'change');
    await eventually(() => expect(target.textContent).toContain('Resolved by ops@example.test'));
    expect(findButton(target, 'Reopen')).toBeDefined();
  });

  it('hides triage actions for read-only users', async () => {
    const finding = makeAlertFinding();
    serve(routes({ 'GET /api/v1/notifications/alerts': { items: [finding] } }), ['read']);

    const { target } = mountWithState(AlertFindings, { canTriage: false, installationWide: false });
    await eventually(() => expect(target.textContent).toContain('Route latency'));
    expect(findButton(target, 'Resolve')).toBeUndefined();
    expect(findButton(target, 'Dismiss')).toBeUndefined();
  });
});

describe('AlertBell topbar popover', () => {
  it('shows open count badge and lazily fetches open alerts on click', async () => {
    const finding = makeAlertFinding();
    const listFetched = vi.fn();

    serve(
      routes({
        'GET /api/v1/notifications/alerts/count': { open_count: 3 },
        'GET /api/v1/notifications/alerts': () => {
          listFetched();
          return json({ items: [finding] });
        }
      }),
      ['read']
    );

    const { target } = mountWithState(AlertBell, undefined, { attach: true });
    await eventually(() => expect(target.textContent).toContain('3'));
    expect(listFetched).not.toHaveBeenCalled();

    const trigger = target.querySelector<HTMLButtonElement>('button[aria-haspopup="dialog"]');
    expect(trigger?.getAttribute('aria-label')).toBe('Alerts (3 open)');
    trigger!.click();

    await eventually(() => expect(listFetched).toHaveBeenCalledOnce());
    await eventually(() => expect(target.textContent).toContain('Route latency'));
    const viewAll = [...target.querySelectorAll('a')].find((a) => a.textContent?.trim() === 'View all alerts');
    expect(viewAll?.getAttribute('href')).toBe('/notifications/alerts');
    const panel = target.querySelector('[role="dialog"]');
    expect(document.activeElement).toBe(panel);
    expect(trigger?.getAttribute('aria-controls')).toBe(panel?.id);
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }));
    await eventually(() => expect(target.querySelector('[role="dialog"]')).toBeNull());
    expect(document.activeElement).toBe(trigger);
  });

  it('does not render when user lacks alert read permission', () => {
    serve(routes({ 'GET /api/v1/notifications/alerts/count': { open_count: 2 } }), []);
    const { target } = mountWithState(AlertBell);
    expect(target.querySelector('button')).toBeNull();
  });
});

describe('optional rule destination', () => {
  it('displays In-app only for rules without a destination and allows creating one without a destination', async () => {
    const inAppRule = makeRule({
      id: 'rule-in-app',
      name: 'Default provider error rate',
      event: 'provider.error_rate',
      destination_id: null,
      destination_name: null
    });
    const created = vi.fn<(body: Record<string, unknown>) => void>();

    serve(
      routes({
        'GET /api/v1/notifications/rules': { items: [inAppRule] },
        'GET /api/v1/notifications/destinations': { items: [] },
        'GET /api/v1/api-keys': { items: [] },
        'GET /api/v1/budget-groups': { items: [] },
        'POST /api/v1/notifications/rules': async (request) => {
          const body = (await request.json()) as Record<string, unknown>;
          created(body);
          return json({ ...inAppRule, ...body, id: 'created-in-app' }, 201);
        }
      }),
      ['read', 'keys', 'settings']
    );

    const { target } = mountWithState(
      NotificationRules,
      { canManage: true, installationWide: true, canDelete: false },
      { attach: true }
    );
    await eventually(() => expect(target.textContent).toContain('In-app only'));

    findButton(target, 'New rule')!.click();
    const eventSelect = await eventually(() => {
      const select = [...document.querySelectorAll<HTMLSelectElement>('dialog select')].find((el) =>
        el.querySelector('option[value="provider.error_rate"]')
      );
      expect(select).toBeDefined();
      return select!;
    });
    setFieldValue(eventSelect, 'provider.error_rate', 'change');

    const nameInput = document.querySelector<HTMLInputElement>('dialog input[required]')!;
    setFieldValue(nameInput, 'In-app error monitor');

    const createButton = findButton(document, 'Create rule')!;
    await eventually(() => expect(createButton.disabled).toBe(false));
    createButton.click();

    await eventually(() => expect(created).toHaveBeenCalledOnce());
    expect(created.mock.calls[0][0]).toMatchObject({
      name: 'In-app error monitor',
      event: 'provider.error_rate',
      destination_id: null
    });
  });
});
