import { describe, expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { goto } from '$app/navigation';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState, setFieldValue } from '#test/mount.js';
import AuditPage from './AuditPage.svelte';

vi.mock('$app/navigation', () => ({ goto: vi.fn() }));

const auditEvents = [
  {
    id: 'evt-1',
    occurred_at: '2026-12-24T01:00:00Z',
    actor_type: 'user',
    actor_user_id: 'user-1',
    actor_label: 'Alex Rivera',
    action: 'provider.update',
    resource_type: 'provider',
    resource_id: 'prov-123',
    outcome: 'success',
    source_ip: '10.0.0.1',
    user_agent_family: 'Chrome',
    before_value: { name: 'Old Provider', max_budget: 100 },
    after_value: { name: 'New Provider', max_budget: 200 }
  },
  {
    id: 'evt-2',
    occurred_at: '2026-12-24T00:30:00Z',
    actor_type: 'system',
    action: 'setting.update',
    resource_type: 'setting',
    resource_id: 'retention_days',
    outcome: 'success',
    source_ip: null,
    user_agent_family: null
  },
  {
    id: 'evt-3',
    occurred_at: '2026-12-24T00:15:00Z',
    actor_type: 'system',
    action: 'custom_domain.sync',
    resource_type: 'custom_widget',
    resource_id: 'wid-9',
    outcome: 'success',
    source_ip: null,
    user_agent_family: null
  }
];

describe('AuditPage structured pickers and resource links', () => {
  it('exposes structured Action and Resource type pickers and renders plain labels with copy buttons', async () => {
    serve(routes({ 'GET /api/v1/audit': { items: auditEvents }, 'GET /api/v1/users': { items: [] } }), [
      'read',
      'access_read'
    ]);

    const { target } = mountWithState(AuditPage, {}, { attach: true });

    await eventually(() => {
      const providerLink = [...target.querySelectorAll('a')].find(
        (anchor) => anchor.textContent?.trim() === 'prov-123'
      );
      expect(providerLink?.getAttribute('href')).toBe('/providers/prov-123');
    });

    // Table rows display plain-language action and resource labels (with fallback for unlisted values)
    const rows = [...target.querySelectorAll('tbody tr')];
    expect(rows).toHaveLength(3);
    expect(rows[0].querySelector('td:nth-child(3)')?.textContent?.trim()).toBe('Provider updated');
    expect(rows[0].querySelector('td:nth-child(4) strong')?.textContent?.trim()).toBe('Provider');
    expect(rows[1].querySelector('td:nth-child(3)')?.textContent?.trim()).toBe('Setting updated');
    expect(rows[1].querySelector('td:nth-child(4) strong')?.textContent?.trim()).toBe('Setting');
    expect(rows[2].querySelector('td:nth-child(3)')?.textContent?.trim()).toBe('Custom domain sync');
    expect(rows[2].querySelector('td:nth-child(4) strong')?.textContent?.trim()).toBe('Custom widget');

    // Supported resource gets link + copy button; non-routable setting gets plain text + copy button
    expect(target.querySelector('button[aria-label="Copy Provider ID prov-123"]')).not.toBeNull();
    expect(target.querySelector('button[aria-label="Copy Setting ID retention_days"]')).not.toBeNull();
    expect(target.querySelector('button[aria-label="Copy Custom widget ID wid-9"]')).not.toBeNull();
    const settingLink = [...target.querySelectorAll('a')].find(
      (anchor) => anchor.textContent?.trim() === 'retention_days'
    );
    expect(settingLink).toBeUndefined();

    // Action picker is a combobox with structured known taxonomy options
    const actionInput = target.querySelector<HTMLInputElement>('input[role="combobox"]');
    expect(actionInput).not.toBeNull();
    setFieldValue(actionInput!, 'provider.update');
    flushSync();

    await eventually(() => {
      const options = [...target.querySelectorAll('[role="option"]')];
      expect(options.some((opt) => opt.textContent?.includes('Provider updated'))).toBe(true);
    });
  });

  it('gates resource links by role permissions while keeping copy buttons', async () => {
    serve(routes({ 'GET /api/v1/audit': { items: auditEvents } }), ['access_read']);

    const { target } = mountWithState(AuditPage, {}, { attach: true });

    await eventually(() => {
      expect(target.textContent).toContain('prov-123');
    });

    const providerLink = [...target.querySelectorAll('a')].find((anchor) => anchor.textContent?.trim() === 'prov-123');
    expect(providerLink).toBeUndefined();
    expect(target.querySelector('button[aria-label="Copy Provider ID prov-123"]')).not.toBeNull();
  });

  it('exposes unified Export menu, expanded More filters, and expandable filtered diff rows', async () => {
    const createUrl = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:audit-export');
    const revokeUrl = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});
    try {
      const csvUrls: string[] = [];
      const jsonlUrls: string[] = [];
      serve(
        routes({
          'GET /api/v1/audit': { items: auditEvents },
          'GET /api/v1/audit/export.csv': (request) => {
            csvUrls.push(request.url);
            return new Response('id,action\nevt-1,provider.update\n', {
              status: 200,
              headers: { 'Content-Type': 'text/csv; charset=utf-8' }
            });
          },
          'GET /api/v1/audit/export.jsonl': (request) => {
            jsonlUrls.push(request.url);
            return new Response('{"id":"evt-1"}\n', {
              status: 200,
              headers: { 'Content-Type': 'application/x-ndjson; charset=utf-8' }
            });
          },
          'GET /api/v1/users': { items: [] },
          'GET /api/v1/management-tokens': { items: [] }
        }),
        ['read', 'access_read']
      );

      const { target } = mountWithState(AuditPage, {}, { attach: true });

      await eventually(() => {
        expect(target.textContent).toContain('View diff');
      });

      const exportTrigger = target.querySelector<HTMLButtonElement>('header button[popovertarget]');
      expect(exportTrigger?.textContent?.trim()).toBe('Export');

      const buttons = [...target.querySelectorAll('button')];
      const exportCsvBtn = buttons.find((b) => b.textContent?.trim() === 'Export CSV');
      const exportJsonlBtn = buttons.find((b) => b.textContent?.trim() === 'Export JSONL');
      expect(exportCsvBtn).toBeDefined();
      expect(exportJsonlBtn).toBeDefined();

      // Open More filters and verify Actor type, Management token, and Source IP inputs exist
      const moreSummary = target.querySelector('summary');
      expect(moreSummary).not.toBeNull();
      moreSummary!.click();
      flushSync();

      await eventually(() => {
        expect(target.textContent).toContain('Actor type');
        expect(target.textContent).toContain('Management token');
        expect(target.textContent).toContain('Source IP');
      });

      // Expand diff on the first event row and verify formatted before/after values and StatusBadge appear
      const viewDiffBtn = [...target.querySelectorAll('button')].find((b) => b.textContent?.includes('View diff'));
      expect(viewDiffBtn).toBeDefined();
      viewDiffBtn!.click();
      flushSync();

      await eventually(() => {
        const diffRegion = target.querySelector('[role="region"][aria-label="Change diff"]');
        expect(diffRegion).not.toBeNull();
        expect(diffRegion?.textContent).toContain('2 changed · 0 unchanged');
        expect(diffRegion?.textContent).toContain('Modified');
        expect(diffRegion?.textContent).toContain('Old Provider');
        expect(diffRegion?.textContent).toContain('New Provider');
        expect(diffRegion?.textContent).toContain('max_budget');
      });

      // Trigger CSV and JSONL export requests in clean state
      exportCsvBtn!.click();
      exportJsonlBtn!.click();
      await eventually(() => {
        expect(csvUrls).toHaveLength(1);
        expect(jsonlUrls).toHaveLength(1);
        expect(createUrl).toHaveBeenCalledTimes(2);
      });

      // Edit Outcome filter without clicking Apply -> dirty indicator and inline warning appear
      const outcomeSelect = target.querySelector<HTMLSelectElement>('select');
      expect(outcomeSelect).not.toBeNull();
      setFieldValue(outcomeSelect!, 'failure');
      flushSync();

      expect(target.textContent).toContain('Unapplied changes');
      expect(target.textContent).toContain('Unapplied filter changes');

      // Apply & export CSV sends the newly selected outcome filter
      const applyAndExportCsv = [...target.querySelectorAll('button')].find(
        (b) => b.textContent?.trim() === 'Apply & export CSV'
      );
      expect(applyAndExportCsv).toBeDefined();
      applyAndExportCsv!.click();
      await eventually(() => {
        expect(csvUrls).toHaveLength(2);
        expect(new URL(csvUrls[1]).searchParams.get('outcome')).toBe('failure');
        expect(vi.mocked(goto).mock.calls.at(-1)?.[0]).toBe('/audit?outcome=failure');
      });

      // Invalid time range blocks Apply & export CSV and surfaces validation message without downloading
      const dateInputs = [...target.querySelectorAll<HTMLInputElement>('input[type="datetime-local"]')];
      expect(dateInputs).toHaveLength(2);
      setFieldValue(dateInputs[0], '2026-12-27T12:00');
      setFieldValue(dateInputs[1], '2026-12-27T11:00');
      flushSync();

      const applyAndExportInvalid = [...target.querySelectorAll('button')].find(
        (b) => b.textContent?.trim() === 'Apply & export CSV'
      );
      applyAndExportInvalid!.click();
      flushSync();
      expect(target.textContent).toContain('Occurred before must be later than occurred after.');
      expect(csvUrls).toHaveLength(2);
    } finally {
      createUrl.mockRestore();
      revokeUrl.mockRestore();
    }
  });
});
