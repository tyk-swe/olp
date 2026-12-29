import { expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import ExposurePage from './ExposurePage.svelte';
import ToolCallDetailPage from './ToolCallDetailPage.svelte';
import ToolCallsPage from './ToolCallsPage.svelte';

it.each([
  {
    name: 'tool calls',
    path: '/api/v1/mcp-tool-calls',
    mount: () => mountWithState(ToolCallsPage, {}, { attach: true })
  },
  {
    name: 'provisional exposure',
    path: '/api/v1/execution-debits',
    mount: () => mountWithState(ExposurePage, {}, { attach: true })
  }
])('filters $name by an API key UUID', async ({ path, mount }) => {
  const requestedKey = vi.fn();
  serve((request) => {
    const url = new URL(request.url);
    if (url.pathname === path) requestedKey(url.searchParams.get('api_key_id'));
    return json({ items: [] });
  });
  const { target } = mount();
  const key = crypto.randomUUID();

  setFieldValue(findControl(target, 'API key (optional)'), key);
  clickButton(target, 'Filter');

  await eventually(() => expect(requestedKey).toHaveBeenLastCalledWith(key));
});

it('links per-field validation errors and focuses the first invalid control in ToolCallDetailPage', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/mcp-tool-calls/call-1') {
        return json({ id: 'call-1', status: 'outcome_unknown' });
      }
      return json({});
    },
    ['read', 'configure', 'usage']
  );

  const { target } = mountWithState(ToolCallDetailPage, { callID: 'call-1' }, { attach: true });
  await eventually(() => expect(target.querySelector('form')).not.toBeNull());

  const evidence = findControl(target, 'Evidence SHA256 digest', HTMLInputElement);
  const cost = findControl(target, 'Observed cost', HTMLInputElement);
  const charge = findControl(target, 'Observed charge', HTMLInputElement);
  const reviewed = findControl(target, 'I reviewed the evidence and amounts', HTMLInputElement);

  setFieldValue(evidence, 'not-a-digest');
  setFieldValue(cost, '-1');
  setFieldValue(charge, 'abc');
  submitForm(target);

  await eventually(() => {
    for (const control of [evidence, cost, charge, reviewed]) {
      expect(control.getAttribute('aria-invalid')).toBe('true');
      const errorId = control.getAttribute('aria-describedby')?.split(' ').find(Boolean);
      expect(errorId).toBeTruthy();
      const alert = errorId ? target.querySelector<HTMLElement>(`#${CSS.escape(errorId)}`) : null;
      expect(alert?.getAttribute('role')).toBe('alert');
      expect(alert?.textContent?.trim()).toBeTruthy();
    }
    expect(document.activeElement).toBe(evidence);
  });
  expect(target.querySelector('[role="alert"]:not(.field-error)')).toBeNull();
});

it('renders MCP analytics KPIs, server name, duration column, and applies breakdown drill-down filters', async () => {
  const serverID = crypto.randomUUID();
  const seenListQueries: URLSearchParams[] = [];

  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/mcp-tool-calls/analytics') {
        return json({
          summary: {
            call_count: 12,
            error_count: 3,
            error_rate: 0.25,
            mean_latency_ms: 185,
            p50_latency_ms: 140,
            p95_latency_ms: 420
          },
          items: [
            {
              bucket: '2026-03-01T10:00:00Z',
              call_count: 12,
              error_count: 3,
              error_rate: 0.25,
              mean_latency_ms: 185,
              p50_latency_ms: 140,
              p95_latency_ms: 420
            }
          ]
        });
      }
      if (url.pathname === '/api/v1/mcp-tool-calls/analytics/breakdown') {
        return json({
          dimension: url.searchParams.get('dimension') ?? 'server',
          items: [
            {
              dimension: serverID,
              label: 'Billing MCP',
              call_count: 12,
              error_count: 3,
              error_rate: 0.25,
              mean_latency_ms: 185,
              p50_latency_ms: 140,
              p95_latency_ms: 420
            }
          ]
        });
      }
      if (url.pathname === '/api/v1/mcp-tool-calls') {
        seenListQueries.push(url.searchParams);
        return json({
          items: [
            {
              id: 'call-completed',
              dispatch_id: 'disp-1',
              api_key_id: 'key-1',
              project_id: 'proj-1',
              toolset_id: 'ts-1',
              toolset_revision_id: 'ts-rev-1',
              server_id: serverID,
              server_name: 'Billing MCP',
              server_revision_id: 'srv-rev-1',
              tool_alias: 't_00000000000000000000000000000001_00000000000000000000000000000002',
              input_digest: 'a'.repeat(64),
              result_digest: 'b'.repeat(64),
              status: 'upstream_error',
              is_error: true,
              started_at: '2026-03-01T10:00:00Z',
              completed_at: '2026-03-01T10:00:00.245Z',
              duration_ms: 245,
              created_at: '2026-03-01T10:00:00Z',
              call_digest: null,
              debit_state: 'settled',
              cost_bound: '1',
              charge_bound: '1',
              observed_cost: '0',
              observed_charge: '0',
              remaining_cost: '0',
              remaining_charge: '0',
              unit_price: null,
              pricing_state: 'unpriced',
              currency: null,
              guardrail_decisions: [],
              identity_decisions: []
            },
            {
              id: 'call-pending',
              dispatch_id: 'disp-2',
              api_key_id: 'key-1',
              project_id: 'proj-1',
              toolset_id: 'ts-1',
              toolset_revision_id: 'ts-rev-1',
              server_id: serverID,
              server_name: 'Billing MCP',
              server_revision_id: 'srv-rev-1',
              tool_alias: 't_00000000000000000000000000000001_00000000000000000000000000000003',
              input_digest: 'a'.repeat(64),
              result_digest: null,
              status: 'dispatched',
              is_error: false,
              started_at: '2026-03-01T10:01:00Z',
              completed_at: null,
              duration_ms: null,
              created_at: '2026-03-01T10:01:00Z',
              call_digest: null,
              debit_state: 'dispatched',
              cost_bound: '1',
              charge_bound: '1',
              observed_cost: '0',
              observed_charge: '0',
              remaining_cost: '1',
              remaining_charge: '1',
              unit_price: null,
              pricing_state: 'unpriced',
              currency: null,
              guardrail_decisions: [],
              identity_decisions: []
            }
          ],
          next_cursor: null
        });
      }
      return json({ items: [] });
    },
    ['read']
  );

  const { target } = mountWithState(ToolCallsPage, {}, { attach: true });

  await eventually(() => {
    expect(target.textContent).toContain('Billing MCP');
    expect(target.textContent).toContain('25%');
    expect(target.textContent).toContain('140 ms');
    expect(target.textContent).toContain('420 ms');
    expect(target.textContent).toContain('245 ms');
    expect(target.textContent).toContain('Pending');
  });

  // Clicking breakdown drill-down button filters the list by server_id
  clickButton(target, 'Filter calls');
  await eventually(() => {
    expect(seenListQueries.at(-1)?.get('server_id')).toBe(serverID);
  });

  // Submitting additional filters sends tool_alias, status, is_error, and time range
  setFieldValue(findControl(target, 'Tool alias', HTMLInputElement), 't_alias');
  const statusSelect = findControl(target, 'Status', HTMLSelectElement);
  statusSelect.value = 'upstream_error';
  statusSelect.dispatchEvent(new Event('change', { bubbles: true }));
  const rangeSelect = findControl(target, 'Time range', HTMLSelectElement);
  rangeSelect.value = '24h';
  rangeSelect.dispatchEvent(new Event('change', { bubbles: true }));
  const errorToggle = findControl(target, 'Errors only', HTMLInputElement);
  errorToggle.click();
  clickButton(target, 'Filter');

  await eventually(() => {
    const latest = seenListQueries.at(-1);
    expect(latest?.get('tool_alias')).toBe('t_alias');
    expect(latest?.get('status')).toBe('upstream_error');
    expect(latest?.get('is_error')).toBe('true');
    expect(latest?.get('started_after')).toBeTruthy();
    expect(latest?.get('started_before')).toBeTruthy();
  });
});

it('renders empty states when no MCP tool calls or analytics exist', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/mcp-tool-calls/analytics') {
        return json({
          summary: {
            call_count: 0,
            error_count: 0,
            error_rate: 0,
            mean_latency_ms: null,
            p50_latency_ms: null,
            p95_latency_ms: null
          },
          items: []
        });
      }
      if (url.pathname === '/api/v1/mcp-tool-calls/analytics/breakdown') {
        return json({ dimension: 'server', items: [] });
      }
      return json({ items: [], next_cursor: null });
    },
    ['read']
  );

  const { target } = mountWithState(ToolCallsPage, {}, { attach: true });

  await eventually(() => {
    expect(target.textContent).toContain('No MCP tool call metrics in this window');
    expect(target.textContent).toContain('No tool calls in this view');
  });
});
