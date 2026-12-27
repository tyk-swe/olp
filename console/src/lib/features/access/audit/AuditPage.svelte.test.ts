import { describe, expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState, setFieldValue } from '#test/mount.js';
import AuditPage from './AuditPage.svelte';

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

  it('exposes Export CSV and Export JSONL buttons, expanded More filters, and expandable diff rows', async () => {
    const createUrl = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:audit-export');
    const revokeUrl = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});
    try {
      let csvRequested = false;
      let jsonlRequested = false;
      serve(
        routes({
          'GET /api/v1/audit': { items: auditEvents },
          'GET /api/v1/audit/export.csv': () => {
            csvRequested = true;
            return new Response('id,action\nevt-1,provider.update\n', {
              status: 200,
              headers: { 'Content-Type': 'text/csv; charset=utf-8' }
            });
          },
          'GET /api/v1/audit/export.jsonl': () => {
            jsonlRequested = true;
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

      // Expand diff on the first event row and verify formatted before/after values appear
      const viewDiffBtn = [...target.querySelectorAll('button')].find((b) => b.textContent?.includes('View diff'));
      expect(viewDiffBtn).toBeDefined();
      viewDiffBtn!.click();
      flushSync();

      await eventually(() => {
        const diffRegion = target.querySelector('[role="region"][aria-label="Change diff"]');
        expect(diffRegion).not.toBeNull();
        expect(diffRegion?.textContent).toContain('Old Provider');
        expect(diffRegion?.textContent).toContain('New Provider');
        expect(diffRegion?.textContent).toContain('max_budget');
      });

      // Trigger CSV and JSONL export requests
      exportCsvBtn!.click();
      exportJsonlBtn!.click();
      await eventually(() => {
        expect(csvRequested).toBe(true);
        expect(jsonlRequested).toBe(true);
        expect(createUrl).toHaveBeenCalledTimes(2);
      });
    } finally {
      createUrl.mockRestore();
      revokeUrl.mockRestore();
    }
  });

  it('pins expanded diffs inside .diff-pin with explicit Before/After labels and supports multiple expanded rows', async () => {
    const multiDiffEvents = [
      auditEvents[0],
      { ...auditEvents[1], before_value: { retention_days: 30 }, after_value: { retention_days: 90 } }
    ];
    serve(routes({ 'GET /api/v1/audit': { items: multiDiffEvents }, 'GET /api/v1/users': { items: [] } }), [
      'read',
      'access_read'
    ]);

    const { target } = mountWithState(AuditPage, {}, { attach: true });

    await eventually(() => {
      const viewButtons = [...target.querySelectorAll('button')].filter((b) => b.textContent?.includes('View diff'));
      expect(viewButtons).toHaveLength(2);
    });

    const viewButtons = [...target.querySelectorAll('button')].filter((b) => b.textContent?.includes('View diff'));
    viewButtons[0].click();
    viewButtons[1].click();
    flushSync();

    await eventually(() => {
      const pinnedDiffs = [...target.querySelectorAll('tr.diff-row td.diff-cell > .diff-pin')];
      expect(pinnedDiffs).toHaveLength(2);
      for (const pin of pinnedDiffs) {
        const region = pin.querySelector('[role="region"][aria-label="Change diff"]');
        expect(region).not.toBeNull();
        const entries = [...region!.querySelectorAll('.diff-entry')];
        expect(entries.length).toBeGreaterThan(0);
        for (const entry of entries) {
          expect(entry.querySelector('.diff-before .diff-label')?.textContent?.trim()).toBe('Before');
          expect(entry.querySelector('.diff-after .diff-label')?.textContent?.trim()).toBe('After');
        }
      }
    });
  });
});
