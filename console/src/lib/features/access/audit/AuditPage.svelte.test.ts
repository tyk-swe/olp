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
        const diffCell = target.querySelector('tr.diff-row > td.diff-cell[colspan="8"]');
        const diffViewport = diffCell?.querySelector('.diff-viewport');
        const diffRegion = diffViewport?.querySelector('[role="region"][aria-label="Change diff"]');
        expect(diffRegion).not.toBeNull();
        expect(diffRegion?.querySelectorAll('table.diff-table tbody tr th[scope=row]')).toHaveLength(2);
        expect(diffRegion?.querySelectorAll('th[scope=col]')).toHaveLength(4);
        expect(diffRegion?.querySelector('.badge')?.textContent).toBe('Changed');
        const sideLabels = [...(diffRegion?.querySelectorAll('.diff-side-label') ?? [])].map((el) =>
          el.textContent?.trim()
        );
        expect(sideLabels).toEqual(['Before', 'After', 'Before', 'After']);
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

  it('keeps multiple expanded inline diffs open simultaneously inside sticky diff viewports', async () => {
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
      const diffButtons = [...target.querySelectorAll('button')].filter((b) => b.textContent?.includes('View diff'));
      expect(diffButtons).toHaveLength(2);
    });

    const diffButtons = [...target.querySelectorAll('button')].filter((b) => b.textContent?.includes('View diff'));
    diffButtons[0].click();
    diffButtons[1].click();
    flushSync();

    await eventually(() => {
      const viewports = target.querySelectorAll('tr.diff-row > td.diff-cell > .diff-viewport');
      expect(viewports).toHaveLength(2);
      const regions = target.querySelectorAll('.diff-viewport > [role="region"][aria-label="Change diff"]');
      expect(regions).toHaveLength(2);
      expect(regions[0].textContent).toContain('Old Provider');
      expect(regions[1].textContent).toContain('retention_days');
    });
  });

  it('isolates concurrent CSV and JSONL export errors, aborts on unmount, and clears errors on filter reset', async () => {
    const createUrl = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:audit-export');
    const revokeUrl = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});
    const jsonlPending = Promise.withResolvers<Response>();
    let abortSignal!: AbortSignal;
    let csvCalls = 0;

    try {
      serve(
        routes({
          'GET /api/v1/audit': { items: auditEvents },
          'GET /api/v1/audit/export.csv': (request) => {
            csvCalls += 1;
            abortSignal = request.signal;
            if (csvCalls === 1) {
              return new Response(JSON.stringify({ title: 'CSV export failed upstream', status: 500 }), {
                status: 500,
                headers: { 'Content-Type': 'application/json' }
              });
            }
            return new Promise<Response>((_resolve, reject) => {
              request.signal.addEventListener(
                'abort',
                () => {
                  const err = new Error('aborted');
                  err.name = 'AbortError';
                  reject(err);
                },
                { once: true }
              );
            });
          },
          'GET /api/v1/audit/export.jsonl': () => jsonlPending.promise,
          'GET /api/v1/users': { items: [] },
          'GET /api/v1/management-tokens': { items: [] }
        }),
        ['read', 'access_read']
      );

      const { target, unmount } = mountWithState(AuditPage, {}, { attach: true });

      await eventually(() => {
        expect(target.textContent).toContain('View diff');
      });

      const buttons = () => [...target.querySelectorAll('button')];
      const exportCsvBtn = () => buttons().find((b) => b.textContent?.trim() === 'Export CSV')!;
      const exportJsonlBtn = () => buttons().find((b) => b.textContent?.trim() === 'Export JSONL')!;
      const resetBtn = () => buttons().find((b) => b.textContent?.trim() === 'Reset')!;

      exportCsvBtn().click();
      exportJsonlBtn().click();

      // CSV fails while JSONL is still in flight; CSV error remains visible after JSONL succeeds.
      await eventually(() => {
        expect(target.textContent).toContain('CSV export failed');
        expect(target.textContent).toContain('CSV export failed upstream');
      });

      jsonlPending.resolve(
        new Response('{"id":"evt-1"}\n', {
          status: 200,
          headers: { 'Content-Type': 'application/x-ndjson; charset=utf-8' }
        })
      );
      await eventually(() => {
        expect(createUrl).toHaveBeenCalledTimes(1);
      });
      expect(target.textContent).toContain('CSV export failed upstream');

      // Resetting filters clears stale export errors.
      resetBtn().click();
      flushSync();
      await eventually(() => {
        expect(target.textContent).not.toContain('CSV export failed upstream');
      });

      // Unmounting during an in-flight export aborts the request and does not trigger another download.
      exportCsvBtn().click();
      await eventually(() => {
        expect(csvCalls).toBe(2);
        expect(abortSignal.aborted).toBe(false);
      });

      await unmount();
      expect(abortSignal.aborted).toBe(true);
      expect(createUrl).toHaveBeenCalledTimes(1);
    } finally {
      createUrl.mockRestore();
      revokeUrl.mockRestore();
    }
  });
});
