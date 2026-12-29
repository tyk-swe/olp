import { eventually } from '#test/eventually.js';
import { describe, expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { routes, serve } from '#lib/session/test/transport.js';
import { mountWithState } from '#test/mount.js';
import type { CreateQueryResult } from '@tanstack/svelte-query';
import type { UsageFeedback, UsageFeedbackBreakdown, UsageSummary } from '#lib/domain/usage/api.js';
import type { usageBreakdown } from '#lib/features/usage/usage.js';
import UsageReport from './UsageReport.svelte';
import type { UsageState } from './usageState.js';

type BreakdownItem = Awaited<ReturnType<typeof usageBreakdown>>['items'][number];

const appliedState: UsageState = {
  filters: { start: '2026-12-23T08:00:00Z', end: '2026-12-24T08:00:00Z' },
  dimension: 'route',
  granularity: 'hour'
};

function makeSummary(overrides: Partial<UsageSummary> = {}): UsageSummary {
  return {
    request_count: 48300,
    input_tokens: '142900000',
    output_tokens: '38400000',
    cached_input_tokens: '16200000',
    cache_write_input_tokens: '2400000',
    cache_write_5m_input_tokens: '2000000',
    cache_write_1h_input_tokens: '400000',
    audio_input_tokens: '0',
    cached_audio_input_tokens: '0',
    audio_output_tokens: '0',
    image_input_tokens: '0',
    cached_image_input_tokens: '0',
    image_output_tokens: '0',
    media_units: '0',
    allocated_commitment: '0',
    charge: '1842.65',
    estimated_cost: '1842.65',
    currency: 'USD',
    uncharged_attempt_count: 0,
    unpriced_count: 0,
    incomplete_count: 0,
    complete: true,
    estimated_attempt_count: 10,
    estimated_input_tokens: '1000',
    reported_input_tokens: '1050',
    coverage: { approximate: false, range_complete: true, excluded_partial_aggregate_boundaries: 0 },
    request_metadata_gap_events: 0,
    uncertain_request_metadata_gap_count: 0,
    request_metadata_consumer: { state: 'healthy', lag_events: 0, pending_events: 0 },
    ...overrides
  };
}

function makeBreakdownItem(overrides: Partial<BreakdownItem> = {}): BreakdownItem {
  return {
    dimension: 'chat-primary',
    request_count: 24100,
    input_tokens: '78200000',
    output_tokens: '19600000',
    cached_input_tokens: '16200000',
    cache_write_input_tokens: '2400000',
    cache_write_5m_input_tokens: '2000000',
    cache_write_1h_input_tokens: '400000',
    audio_input_tokens: '120',
    cached_audio_input_tokens: '0',
    audio_output_tokens: '30',
    image_input_tokens: '400',
    cached_image_input_tokens: '0',
    image_output_tokens: '50',
    media_units: '0',
    allocated_commitment: '12.50',
    charge: '982.40',
    estimated_cost: '982.40',
    currency: 'USD',
    uncharged_attempt_count: 0,
    unpriced_count: 0,
    incomplete_count: 0,
    estimated_attempt_count: 10,
    estimated_input_tokens: '700',
    reported_input_tokens: '1000',
    ...overrides
  };
}

function serveEmptyUnpriced() {
  serve(routes({ 'GET /api/v1/usage/unpriced-breakdown': { items: [] } }), ['read', 'usage']);
}

describe('UsageReport', () => {
  it('renders four core KPI cards in the primary summary row and shows the uncharged badge when nonzero', () => {
    serveEmptyUnpriced();
    const { target } = mountWithState(UsageReport, {
      report: { summary: makeSummary({ uncharged_attempt_count: 3 }), points: [], breakdown: [makeBreakdownItem()] },
      applied: appliedState
    });

    const summarySection = target.querySelector('section[aria-label="Usage summary"]');
    expect(summarySection).not.toBeNull();
    const titles = [...summarySection!.querySelectorAll('.metric-card p')].map((el) => el.textContent?.trim());
    expect(titles).toEqual(['Charge', 'Estimated cost', 'Requests', 'Input / output tokens']);
    expect(summarySection!.textContent).toContain('3 uncharged');
  });

  it('starts with Additional metrics and diagnostics collapsed and reveals all six secondary cards when opened', () => {
    serveEmptyUnpriced();
    const { target } = mountWithState(UsageReport, {
      report: { summary: makeSummary(), points: [], breakdown: [makeBreakdownItem()] },
      applied: appliedState
    });

    const details = [...target.querySelectorAll('details.advanced')].find((el) =>
      el.querySelector('summary')?.textContent?.includes('Additional metrics and diagnostics')
    ) as HTMLDetailsElement | undefined;
    expect(details).toBeDefined();
    expect(details!.open).toBe(false);

    // No specialty badge when media and commitment metrics are zero
    expect(details!.querySelector('summary .badge')).toBeNull();

    details!.open = true;
    details!.dispatchEvent(new Event('toggle'));
    flushSync();

    const secondaryTitles = [...details!.querySelectorAll('.metric-card p')].map((el) => el.textContent?.trim());
    expect(secondaryTitles).toEqual([
      'Cached input tokens',
      'Cache write tokens',
      'Audio / image tokens',
      'Media units',
      'Allocated commitment',
      'Input estimate error'
    ]);
  });

  it('shows a compact active count badge on the disclosure summary when media or commitment metrics are nonzero', () => {
    serveEmptyUnpriced();
    const { target } = mountWithState(UsageReport, {
      report: {
        summary: makeSummary({ audio_input_tokens: '500', media_units: '12', allocated_commitment: '45.00' }),
        points: [],
        breakdown: [makeBreakdownItem()]
      },
      applied: appliedState
    });

    const summary = [...target.querySelectorAll('details.advanced summary')].find((el) =>
      el.textContent?.includes('Additional metrics and diagnostics')
    );
    expect(summary).toBeDefined();
    expect(summary!.querySelector('.badge')?.textContent?.trim()).toBe('3 active');
  });

  it('renders a seven-column breakdown table with leading expand toggles and expands inline secondary and diagnostic fields on toggle', () => {
    serveEmptyUnpriced();
    const { target } = mountWithState(UsageReport, {
      report: {
        summary: makeSummary(),
        points: [],
        breakdown: [makeBreakdownItem(), makeBreakdownItem({ dimension: 'code-assist' })]
      },
      applied: appliedState
    });

    const breakdownSection = target.querySelector('section[aria-labelledby="breakdown-title"]');
    expect(breakdownSection).not.toBeNull();

    const headers = [...breakdownSection!.querySelectorAll('thead th')].map((th) => th.textContent?.trim());
    expect(headers).toEqual([
      'Route',
      'Requests',
      'Input / output tokens',
      'Estimated cost',
      'Charge',
      'Completeness',
      'Actions'
    ]);

    const firstRow = breakdownSection!.querySelector('tbody tr');
    const firstCell = firstRow?.querySelector('td.dimension-cell');
    expect(firstCell).not.toBeNull();
    const toggle = firstCell!.querySelector(
      'button[aria-label="Show details for chat-primary"]'
    ) as HTMLButtonElement | null;
    expect(toggle).not.toBeNull();
    expect(toggle!.getAttribute('aria-expanded')).toBe('false');
    expect(toggle!.getAttribute('aria-controls')).toBeNull();
    expect(firstCell!.querySelector('.entity-ref.truncate')).not.toBeNull();
    expect(firstCell!.querySelector('.entity-label')?.getAttribute('title')).toBe('chat-primary');
    expect(
      Boolean(
        toggle!.compareDocumentPosition(firstCell!.querySelector('.entity-ref')!) & Node.DOCUMENT_POSITION_FOLLOWING
      )
    ).toBe(true);
    expect(breakdownSection!.querySelector('tr.detail-row')).toBeNull();

    toggle!.click();
    flushSync();

    expect(toggle!.getAttribute('aria-expanded')).toBe('true');
    expect(toggle!.getAttribute('aria-label')).toBe('Hide details for chat-primary');

    const detailRow = breakdownSection!.querySelector('tr.detail-row');
    expect(detailRow).not.toBeNull();
    expect(detailRow!.id).toBe('usage-breakdown-detail-0');
    expect(toggle!.getAttribute('aria-controls')).toBe(detailRow!.id);
    expect(detailRow!.querySelector('td')?.getAttribute('colspan')).toBe('7');

    const labels = [...detailRow!.querySelectorAll('dt')].map((dt) => dt.textContent?.trim());
    expect(labels).toEqual([
      'Cached input',
      'Cache write',
      'Audio tokens',
      'Image tokens',
      'Allocated commitment',
      'Estimated / reported input',
      'Estimate error'
    ]);

    expect(detailRow!.textContent).toContain('16.2M');
    expect(detailRow!.textContent).toContain('2.4M');
    expect(detailRow!.textContent).toContain('120 / 30');
    expect(detailRow!.textContent).toContain('400 / 50');
    expect(detailRow!.textContent).toContain('$12.50');
    expect(detailRow!.textContent).toContain('700 / 1,000');
    expect(detailRow!.textContent).toContain('-30.0%');

    // Collapsing removes the inline detail row
    toggle!.click();
    flushSync();
    expect(toggle!.getAttribute('aria-expanded')).toBe('false');
    expect(toggle!.getAttribute('aria-controls')).toBeNull();
    expect(breakdownSection!.querySelector('tr.detail-row')).toBeNull();
  });

  it('uses colspan 6 for the expanded detail row when the user cannot view requests', () => {
    serve(routes({ 'GET /api/v1/usage/unpriced-breakdown': { items: [] } }), []);
    const { target } = mountWithState(UsageReport, {
      report: { summary: makeSummary(), points: [], breakdown: [makeBreakdownItem()] },
      applied: appliedState
    });

    const breakdownSection = target.querySelector('section[aria-labelledby="breakdown-title"]');
    const headers = [...breakdownSection!.querySelectorAll('thead th')].map((th) => th.textContent?.trim());
    expect(headers).toEqual(['Route', 'Requests', 'Input / output tokens', 'Estimated cost', 'Charge', 'Completeness']);

    const toggle = breakdownSection!.querySelector(
      'button[aria-label="Show details for chat-primary"]'
    ) as HTMLButtonElement | null;
    expect(toggle).not.toBeNull();
    toggle!.click();
    flushSync();

    const detailRow = breakdownSection!.querySelector('tr.detail-row');
    expect(detailRow?.querySelector('td')?.getAttribute('colspan')).toBe('6');
  });

  it('renders explicit uncharged text in breakdown row warning badges matching the summary card', () => {
    serveEmptyUnpriced();
    const { target } = mountWithState(UsageReport, {
      report: {
        summary: makeSummary({ uncharged_attempt_count: 5 }),
        points: [],
        breakdown: [
          makeBreakdownItem({ dimension: 'route-with-uncharged', uncharged_attempt_count: 4 }),
          makeBreakdownItem({ dimension: 'route-all-charged', uncharged_attempt_count: 0 })
        ]
      },
      applied: appliedState
    });

    const breakdownSection = target.querySelector('section[aria-labelledby="breakdown-title"]');
    const rows = [...breakdownSection!.querySelectorAll('tbody tr')];
    expect(rows).toHaveLength(2);

    const firstRowChargeCell = rows[0]!.querySelectorAll('td')[4];
    const badge = firstRowChargeCell?.querySelector('.badge.warning');
    expect(badge).not.toBeNull();
    expect(badge?.textContent?.trim()).toBe('4 uncharged');

    const secondRowChargeCell = rows[1]!.querySelectorAll('td')[4];
    expect(secondRowChargeCell?.querySelector('.badge.warning')).toBeNull();
  });

  it('renders p95 latency, p95 TTFT, and error rate summary cards when telemetry is provided', () => {
    serveEmptyUnpriced();
    const telemetry = {
      data: {
        summary: {
          request_count: 1000,
          error_count: 25,
          error_rate: 0.025,
          mean_latency_ms: 215,
          p50_latency_ms: 170,
          p95_latency_ms: 640,
          p95_ttft_ms: 112,
          mean_output_tps: 68.4
        },
        items: [],
        coverage: { range_complete: true, retention_days: 30, retained_since: '2026-11-24T08:00:00Z' }
      },
      isPending: false,
      isError: false
    } as unknown as Parameters<typeof UsageReport>[1]['telemetry'];

    const { target } = mountWithState(UsageReport, {
      report: { summary: makeSummary(), points: [], breakdown: [makeBreakdownItem()] },
      applied: appliedState,
      telemetry
    });

    const telemetrySection = target.querySelector('section[aria-label="Latency and reliability summary"]');
    expect(telemetrySection).not.toBeNull();
    const titles = [...telemetrySection!.querySelectorAll('.metric-card p')].map((el) => el.textContent?.trim());
    expect(titles).toEqual(['p95 latency', 'p95 TTFT', 'Error rate']);
    expect(telemetrySection!.textContent).toContain('640 ms');
    expect(telemetrySection!.textContent).toContain('112 ms');
    expect(telemetrySection!.textContent).toContain('2.5%');
  });

  it('joins grouped telemetry rows by dimension, shows latency/error/TPS columns, expanded details, and dashes for missing rows', () => {
    serveEmptyUnpriced();
    const telemetryBreakdown = {
      data: {
        items: [
          {
            dimension: 'chat-primary',
            request_count: 24100,
            error_count: 241,
            error_rate: 0.01,
            mean_latency_ms: 312,
            p50_latency_ms: 245,
            p95_latency_ms: 820,
            p95_ttft_ms: 140,
            mean_output_tps: 64.5
          }
        ],
        coverage: { range_complete: true, retention_days: 30, retained_since: '2026-11-24T08:00:00Z' }
      },
      isPending: false,
      isError: false
    } as unknown as Parameters<typeof UsageReport>[1]['telemetryBreakdown'];

    const { target } = mountWithState(UsageReport, {
      report: {
        summary: makeSummary(),
        points: [],
        breakdown: [makeBreakdownItem({ dimension: 'chat-primary' }), makeBreakdownItem({ dimension: 'legacy-route' })]
      },
      applied: appliedState,
      telemetryBreakdown
    });

    const breakdownSection = target.querySelector('section[aria-labelledby="breakdown-title"]');
    expect(breakdownSection).not.toBeNull();
    expect(breakdownSection!.textContent).not.toContain('Telemetry: last');

    const headers = [...breakdownSection!.querySelectorAll('thead th')].map((th) => th.textContent?.trim());
    expect(headers).toEqual([
      'Route',
      'Requests',
      'Input / output tokens',
      'Estimated cost',
      'Charge',
      'p95 latency',
      'Error rate',
      'Output TPS',
      'Completeness',
      'Actions'
    ]);

    const rows = [...breakdownSection!.querySelectorAll('tbody tr')];
    expect(rows).toHaveLength(2);

    const firstCells = [...rows[0]!.querySelectorAll('td')].map((td) => td.textContent?.trim());
    expect(firstCells[5]).toBe('820 ms');
    expect(firstCells[6]).toBe('1%');
    expect(firstCells[7]).toBe('64.5 tok/s');

    const secondCells = [...rows[1]!.querySelectorAll('td')].map((td) => td.textContent?.trim());
    expect(secondCells[5]).toBe('—');
    expect(secondCells[6]).toBe('—');
    expect(secondCells[7]).toBe('—');

    const toggle = rows[0]!.querySelector(
      'button[aria-label="Show details for chat-primary"]'
    ) as HTMLButtonElement | null;
    expect(toggle).not.toBeNull();
    toggle!.click();
    flushSync();

    const detailRow = breakdownSection!.querySelector('tr.detail-row');
    expect(detailRow).not.toBeNull();
    expect(detailRow!.querySelector('td')?.getAttribute('colspan')).toBe('10');

    const detailLabels = [...detailRow!.querySelectorAll('dt')].map((dt) => dt.textContent?.trim());
    expect(detailLabels.slice(0, 3)).toEqual(['Mean latency', 'p50 latency', 'p95 TTFT']);
    expect(detailRow!.textContent).toContain('312 ms');
    expect(detailRow!.textContent).toContain('245 ms');
    expect(detailRow!.textContent).toContain('140 ms');
  });

  it('displays a partial retention badge on the breakdown section when telemetry coverage is incomplete', () => {
    serveEmptyUnpriced();
    const telemetryBreakdown = {
      data: {
        items: [
          {
            dimension: 'chat-primary',
            request_count: 500,
            error_count: 0,
            error_rate: 0,
            mean_latency_ms: 150,
            p50_latency_ms: 120,
            p95_latency_ms: 340,
            p95_ttft_ms: 80,
            mean_output_tps: null
          }
        ],
        coverage: { range_complete: false, retention_days: 30, retained_since: '2026-11-24T08:00:00Z' }
      },
      isPending: false,
      isError: false
    } as unknown as Parameters<typeof UsageReport>[1]['telemetryBreakdown'];

    const { target } = mountWithState(UsageReport, {
      report: { summary: makeSummary(), points: [], breakdown: [makeBreakdownItem({ dimension: 'chat-primary' })] },
      applied: appliedState,
      telemetryBreakdown
    });

    const breakdownSection = target.querySelector('section[aria-labelledby="breakdown-title"]');
    expect(breakdownSection).not.toBeNull();
    const warningBadge = breakdownSection!.querySelector('.section-heading .badge.warning');
    expect(warningBadge?.textContent?.trim()).toBe('Telemetry: last 30 days');

    const cells = [...breakdownSection!.querySelectorAll('tbody tr td')].map((td) => td.textContent?.trim());
    expect(cells[5]).toBe('340 ms');
    expect(cells[6]).toBe('0%');
    expect(cells[7]).toBe('—');
  });

  it('renders a loading skeleton in the latency and reliability summary section while telemetry is pending', () => {
    serveEmptyUnpriced();
    const telemetry = {
      data: undefined,
      error: null,
      isPending: true,
      isError: false,
      isFetching: true,
      refetch: vi.fn()
    } as unknown as Parameters<typeof UsageReport>[1]['telemetry'];

    const { target } = mountWithState(UsageReport, {
      report: { summary: makeSummary(), points: [], breakdown: [makeBreakdownItem()] },
      applied: appliedState,
      telemetry
    });

    const telemetrySection = target.querySelector('section[aria-label="Latency and reliability summary"]');
    expect(telemetrySection).not.toBeNull();
    expect(telemetrySection!.querySelector('.skeleton[role="status"]')).not.toBeNull();
    expect(telemetrySection!.textContent).toContain('Loading latency and reliability summary');
    expect(telemetrySection!.querySelectorAll('.metric-card')).toHaveLength(0);
    expect(telemetrySection!.textContent).not.toContain('—');
  });

  it('replaces telemetry summary cards with a retryable danger callout on initial error', () => {
    serveEmptyUnpriced();
    const refetch = vi.fn();
    const telemetry = {
      data: undefined,
      error: new Error('Service temporarily unavailable.'),
      isPending: false,
      isError: true,
      isFetching: false,
      refetch
    } as unknown as Parameters<typeof UsageReport>[1]['telemetry'];

    const { target } = mountWithState(UsageReport, {
      report: { summary: makeSummary(), points: [], breakdown: [makeBreakdownItem()] },
      applied: appliedState,
      telemetry
    });

    const telemetrySection = target.querySelector('section[aria-label="Latency and reliability summary"]');
    expect(telemetrySection).not.toBeNull();
    expect(telemetrySection!.querySelectorAll('.metric-card')).toHaveLength(0);
    const alert = telemetrySection!.querySelector('[role="alert"]');
    expect(alert).not.toBeNull();
    expect(alert!.textContent).toContain('Service temporarily unavailable.');

    const retryButton = telemetrySection!.querySelector('button') as HTMLButtonElement | null;
    expect(retryButton?.textContent).toContain('Try again');
    retryButton!.click();
    expect(refetch).toHaveBeenCalledTimes(1);
  });

  it('keeps prior telemetry summary cards visible below a retryable danger callout when refresh fails', () => {
    serveEmptyUnpriced();
    const refetch = vi.fn();
    const telemetry = {
      data: {
        summary: {
          request_count: 1000,
          error_count: 25,
          error_rate: 0.025,
          mean_latency_ms: 215,
          p50_latency_ms: 170,
          p95_latency_ms: 640,
          p95_ttft_ms: 112,
          mean_output_tps: 68.4
        },
        items: [],
        coverage: { range_complete: true, retention_days: 30, retained_since: '2026-11-24T08:00:00Z' }
      },
      error: new Error('Upstream timeout'),
      isPending: false,
      isError: true,
      isFetching: false,
      refetch
    } as unknown as Parameters<typeof UsageReport>[1]['telemetry'];

    const { target } = mountWithState(UsageReport, {
      report: { summary: makeSummary(), points: [], breakdown: [makeBreakdownItem()] },
      applied: appliedState,
      telemetry
    });

    const telemetrySection = target.querySelector('section[aria-label="Latency and reliability summary"]');
    expect(telemetrySection).not.toBeNull();
    const alert = telemetrySection!.querySelector('[role="alert"]');
    const grid = telemetrySection!.querySelector('.metric-grid.telemetry-metrics');
    expect(alert).not.toBeNull();
    expect(grid).not.toBeNull();
    expect(Boolean(alert!.compareDocumentPosition(grid!) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
    expect(alert!.textContent).toContain('Upstream timeout');
    expect(grid!.textContent).toContain('640 ms');
    expect(grid!.textContent).toContain('112 ms');
    expect(grid!.textContent).toContain('2.5%');

    const retryButton = alert!.querySelector('button') as HTMLButtonElement | null;
    expect(retryButton?.textContent).toContain('Try again');
    retryButton!.click();
    expect(refetch).toHaveBeenCalledTimes(1);
  });

  it('shows a loading badge and inline skeletons in breakdown and detail telemetry cells while telemetryBreakdown is pending', async () => {
    serveEmptyUnpriced();
    const telemetryBreakdown = {
      data: undefined,
      error: null,
      isPending: true,
      isError: false,
      isFetching: true,
      refetch: vi.fn()
    } as unknown as Parameters<typeof UsageReport>[1]['telemetryBreakdown'];

    const { target } = mountWithState(UsageReport, {
      report: { summary: makeSummary(), points: [], breakdown: [makeBreakdownItem({ dimension: 'chat-primary' })] },
      applied: appliedState,
      telemetryBreakdown,
      feedbackBreakdown: telemetryBreakdown as unknown as Parameters<typeof UsageReport>[1]['feedbackBreakdown']
    });

    const breakdownSection = target.querySelector('section[aria-labelledby="breakdown-title"]');
    expect(breakdownSection).not.toBeNull();
    const headerBadges = [...breakdownSection!.querySelectorAll('.breakdown-badges .badge')].map((el) =>
      el.textContent?.trim()
    );
    expect(headerBadges).toContain('Loading telemetry…');

    const firstRow = breakdownSection!.querySelector('tbody tr');
    const cells = [...firstRow!.querySelectorAll('td')];
    expect(cells[1]!.textContent?.trim()).toBe('24.1K');
    expect(cells[5]!.querySelector('.skeleton.inline')).not.toBeNull();
    expect(cells[6]!.querySelector('.skeleton.inline')).not.toBeNull();
    expect(cells[7]!.querySelector('.skeleton.inline')).not.toBeNull();

    // Billing breakdown row remains interactive and detail row shows inline skeletons for telemetry fields
    const toggle = firstRow!.querySelector(
      'button[aria-label="Show details for chat-primary"]'
    ) as HTMLButtonElement | null;
    expect(toggle).not.toBeNull();
    toggle!.click();
    flushSync();

    const detailRow = breakdownSection!.querySelector('tr.detail-row');
    expect(detailRow).not.toBeNull();
    const detailValues = [...detailRow!.querySelectorAll('dd')];
    expect(detailValues[0]!.querySelector('.skeleton.inline')).not.toBeNull();
    expect(detailValues[1]!.querySelector('.skeleton.inline')).not.toBeNull();
    expect(detailValues[2]!.querySelector('.skeleton.inline')).not.toBeNull();
    expect(detailRow!.textContent).toContain('16.2M');
    expect(breakdownSection!.querySelectorAll('.skeleton[aria-hidden="true"]')).toHaveLength(9);
    expect(breakdownSection!.querySelector('.skeleton[role="status"]')).toBeNull();
    await eventually(() =>
      expect(breakdownSection!.querySelector('.breakdown-badges [role="status"]')?.textContent).toBe(
        'Loading telemetry and feedback…'
      )
    );
  });

  it('renders a retryable danger callout above the breakdown table and marks empty telemetry cells Unavailable on initial error', () => {
    serveEmptyUnpriced();
    const refetch = vi.fn();
    const telemetryBreakdown = {
      data: undefined,
      error: new Error('Per-route telemetry could not be loaded.'),
      isPending: false,
      isError: true,
      isFetching: false,
      refetch
    } as unknown as Parameters<typeof UsageReport>[1]['telemetryBreakdown'];

    const { target } = mountWithState(UsageReport, {
      report: { summary: makeSummary(), points: [], breakdown: [makeBreakdownItem({ dimension: 'chat-primary' })] },
      applied: appliedState,
      telemetryBreakdown
    });

    const breakdownSection = target.querySelector('section[aria-labelledby="breakdown-title"]');
    expect(breakdownSection).not.toBeNull();
    const alert = breakdownSection!.querySelector('[role="alert"]');
    const table = breakdownSection!.querySelector('table');
    expect(alert).not.toBeNull();
    expect(table).not.toBeNull();
    expect(Boolean(alert!.compareDocumentPosition(table!) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
    expect(alert!.textContent).toContain('Per-route telemetry could not be loaded.');

    const retryButton = alert!.querySelector('button') as HTMLButtonElement | null;
    expect(retryButton?.textContent).toContain('Try again');
    retryButton!.click();
    expect(refetch).toHaveBeenCalledTimes(1);

    const firstRow = breakdownSection!.querySelector('tbody tr');
    const cells = [...firstRow!.querySelectorAll('td')].map((td) => td.textContent?.trim());
    expect(cells[1]).toBe('24.1K');
    expect(cells[5]).toBe('Unavailable');
    expect(cells[6]).toBe('Unavailable');
    expect(cells[7]).toBe('Unavailable');

    const toggle = firstRow!.querySelector(
      'button[aria-label="Show details for chat-primary"]'
    ) as HTMLButtonElement | null;
    toggle!.click();
    flushSync();

    const detailRow = breakdownSection!.querySelector('tr.detail-row');
    const detailValues = [...detailRow!.querySelectorAll('dd')].map((dd) => dd.textContent?.trim());
    expect(detailValues.slice(0, 3)).toEqual(['Unavailable', 'Unavailable', 'Unavailable']);
    expect(detailRow!.textContent).toContain('16.2M');
  });

  it('keeps prior telemetry breakdown values while showing a retryable danger callout when refresh fails', () => {
    serveEmptyUnpriced();
    const refetch = vi.fn();
    const telemetryBreakdown = {
      data: {
        items: [
          {
            dimension: 'chat-primary',
            request_count: 24100,
            error_count: 241,
            error_rate: 0.01,
            mean_latency_ms: 312,
            p50_latency_ms: 245,
            p95_latency_ms: 820,
            p95_ttft_ms: 140,
            mean_output_tps: 64.5
          }
        ],
        coverage: { range_complete: true, retention_days: 30, retained_since: '2026-11-24T08:00:00Z' }
      },
      error: new Error('Telemetry store busy'),
      isPending: false,
      isError: true,
      isFetching: false,
      refetch
    } as unknown as Parameters<typeof UsageReport>[1]['telemetryBreakdown'];

    const { target } = mountWithState(UsageReport, {
      report: {
        summary: makeSummary(),
        points: [],
        breakdown: [makeBreakdownItem({ dimension: 'chat-primary' }), makeBreakdownItem({ dimension: 'legacy-route' })]
      },
      applied: appliedState,
      telemetryBreakdown
    });

    const breakdownSection = target.querySelector('section[aria-labelledby="breakdown-title"]');
    const alert = breakdownSection!.querySelector('[role="alert"]');
    expect(alert).not.toBeNull();
    expect(alert!.textContent).toContain('Telemetry store busy');

    const retryButton = alert!.querySelector('button') as HTMLButtonElement | null;
    retryButton!.click();
    expect(refetch).toHaveBeenCalledTimes(1);

    const rows = [...breakdownSection!.querySelectorAll('tbody tr')];
    const firstCells = [...rows[0]!.querySelectorAll('td')].map((td) => td.textContent?.trim());
    expect(firstCells[5]).toBe('820 ms');
    expect(firstCells[6]).toBe('1%');
    expect(firstCells[7]).toBe('64.5 tok/s');

    const secondCells = [...rows[1]!.querySelectorAll('td')].map((td) => td.textContent?.trim());
    expect(secondCells[5]).toBe('—');
    expect(secondCells[6]).toBe('—');
    expect(secondCells[7]).toBe('—');
  });
});

const baseRowFields = {
  request_count: 100,
  input_tokens: '1000',
  output_tokens: '500',
  cached_input_tokens: '0',
  cache_write_input_tokens: '0',
  cache_write_5m_input_tokens: '0',
  cache_write_1h_input_tokens: '0',
  audio_input_tokens: '0',
  cached_audio_input_tokens: '0',
  audio_output_tokens: '0',
  image_input_tokens: '0',
  cached_image_input_tokens: '0',
  image_output_tokens: '0',
  media_units: '0',
  allocated_commitment: '0',
  estimated_attempt_count: 0,
  estimated_input_tokens: '0',
  reported_input_tokens: '0',
  estimated_cost: '12.50',
  charge: '12.50',
  currency: 'USD',
  uncharged_attempt_count: 0,
  unpriced_count: 0,
  incomplete_count: 0
};

const baseSummary = {
  ...baseRowFields,
  complete: true,
  coverage: { approximate: false, excluded_partial_aggregate_boundaries: 0, range_complete: true },
  request_metadata_consumer: { lag_events: 0, pending_events: 0, state: 'healthy' },
  request_metadata_gap_events: 0,
  uncertain_request_metadata_gap_count: 0
};

function makeRow(dimension: string) {
  return { ...baseRowFields, dimension };
}

function makeApplied(dimension: UsageState['dimension'], filters: Partial<UsageState['filters']> = {}): UsageState {
  return {
    dimension,
    granularity: 'hour',
    filters: { start: '2026-12-23T08:00:00.000Z', end: '2026-12-24T08:00:00.000Z', ...filters }
  };
}

describe('UsageReport entity links and View requests actions', () => {
  it('links resolved routes, shows copy buttons, falls back for deleted routes, and builds View requests hrefs', async () => {
    serve(
      routes({
        'GET /api/v1/routes': { items: [{ id: 'route-uuid-1', slug: 'chat-prod-primary', state: 'active' }] },
        'GET /api/v1/usage/unpriced-breakdown': { items: [] }
      }),
      ['read', 'usage']
    );

    const { target } = mountWithState(UsageReport, {
      report: { summary: baseSummary, points: [], breakdown: [makeRow('chat-prod-primary'), makeRow('deleted-route')] },
      applied: makeApplied('route', { model: 'gpt-4o' })
    });

    await eventually(() => {
      const routeLink = [...target.querySelectorAll('a')].find(
        (anchor) => anchor.textContent?.trim() === 'chat-prod-primary'
      );
      expect(routeLink?.getAttribute('href')).toBe('/routes/route-uuid-1');
    });

    expect(target.querySelector('button[aria-label="Copy route ID route-uuid-1"]')).not.toBeNull();
    // Deleted route falls back to plain text + copy button
    const deletedLink = [...target.querySelectorAll('a')].find(
      (anchor) => anchor.textContent?.trim() === 'deleted-route'
    );
    expect(deletedLink).toBeUndefined();
    expect(target.querySelector('button[aria-label="Copy route deleted-route"]')).not.toBeNull();

    const viewRequestsLinks = [...target.querySelectorAll('a')].filter(
      (anchor) => anchor.textContent?.trim() === 'View requests'
    );
    expect(viewRequestsLinks).toHaveLength(2);
    const href = viewRequestsLinks[0].getAttribute('href') ?? '';
    expect(href).toContain('/requests?');
    expect(href).toContain('route=chat-prod-primary');
    expect(href).toContain('model=gpt-4o');
    expect(href).toContain('started_after=2026-12-23T08%3A00%3A00.000Z');
    expect(href).toContain('started_before=2026-12-24T08%3A00%3A00.000Z');
  });

  it('links API keys and projects while keeping system/unassigned sentinels as plain text', async () => {
    serve(
      routes({
        'GET /api/v1/api-keys': { items: [{ id: 'key-uuid-1', name: 'Production backend' }] },
        'GET /api/v1/usage/unpriced-breakdown': { items: [] }
      }),
      ['read', 'usage', 'keys']
    );

    const { target } = mountWithState(UsageReport, {
      report: { summary: baseSummary, points: [], breakdown: [makeRow('key-uuid-1'), makeRow('system')] },
      applied: makeApplied('api_key')
    });

    await eventually(() => {
      const keyLink = [...target.querySelectorAll('a')].find(
        (anchor) => anchor.textContent?.trim() === 'Production backend'
      );
      expect(keyLink?.getAttribute('href')).toBe('/keys/key-uuid-1');
    });

    const systemLink = [...target.querySelectorAll('a')].find((anchor) => anchor.textContent?.trim() === 'system');
    expect(systemLink).toBeUndefined();
    expect(target.textContent).toContain('system');
  });

  it('hides entity links and View requests when the user lacks permissions', () => {
    serve(routes({ 'GET /api/v1/usage/unpriced-breakdown': { items: [] } }), []);

    const { target } = mountWithState(UsageReport, {
      report: { summary: baseSummary, points: [], breakdown: [makeRow('session-abc')] },
      applied: makeApplied('session')
    });

    expect(target.querySelectorAll('a')).toHaveLength(0);
    expect(target.textContent).toContain('session-abc');
  });

  it('renders feedback summary card, score distribution, retention warning badge, breakdown columns, and rated-request drill-downs', () => {
    serveEmptyUnpriced();
    const feedback = {
      data: {
        summary: { feedback_count: 14, rated_request_count: 9, weighted_score: 4.25 },
        distribution: {
          negative_count: 2,
          neutral_count: 1,
          positive_count: 11,
          buckets: [
            { label: '-10 to -5', min: -10, max: -5, count: 1 },
            { label: '-5 to 0', min: -5, max: 0, count: 1 },
            { label: '0', min: 0, max: 0, count: 1 },
            { label: '0 to +5', min: 0, max: 5, count: 5 },
            { label: '+5 to +10', min: 5, max: 10, count: 6 }
          ]
        },
        items: [],
        coverage: { range_complete: false, retention_days: 30, retained_since: '2026-11-24T08:00:00Z' }
      },
      error: null,
      isPending: false,
      isError: false,
      isSuccess: true,
      isFetching: false,
      refetch: vi.fn()
    } as unknown as CreateQueryResult<UsageFeedback>;

    const feedbackBreakdown = {
      data: {
        items: [
          { dimension: 'gpt-4o', feedback_count: 10, rated_request_count: 6, weighted_score: 6.5 },
          { dimension: 'gpt-4o-mini', feedback_count: 4, rated_request_count: 3, weighted_score: 0 }
        ],
        coverage: { range_complete: false, retention_days: 30, retained_since: '2026-11-24T08:00:00Z' }
      },
      error: null,
      isPending: false,
      isError: false,
      isSuccess: true,
      isFetching: false,
      refetch: vi.fn()
    } as unknown as CreateQueryResult<UsageFeedbackBreakdown>;

    const { target } = mountWithState(UsageReport, {
      report: {
        summary: makeSummary(),
        points: [],
        breakdown: [
          makeBreakdownItem({ dimension: 'gpt-4o' }),
          makeBreakdownItem({ dimension: 'gpt-4o-mini' }),
          makeBreakdownItem({ dimension: 'unrated-model' })
        ]
      },
      applied: { ...appliedState, dimension: 'model' },
      feedback,
      feedbackBreakdown
    });

    const feedbackSection = target.querySelector('section[aria-label="Feedback summary"]');
    expect(feedbackSection).not.toBeNull();
    expect(feedbackSection!.textContent).toContain('+4.25');
    expect(feedbackSection!.textContent).toContain('9 rated');
    expect(feedbackSection!.textContent).toContain('14');
    expect(feedbackSection!.textContent).toContain('Last 30 days');
    expect(feedbackSection!.textContent).toContain('2 neg');
    expect(feedbackSection!.textContent).toContain('1 neutral');
    expect(feedbackSection!.textContent).toContain('11 pos');
    expect(feedbackSection!.querySelectorAll('.distribution-row')).toHaveLength(5);

    const summaryLink = feedbackSection!.querySelector('a.requests-link') as HTMLAnchorElement;
    expect(summaryLink?.textContent?.trim()).toBe('View rated requests');
    expect(summaryLink?.getAttribute('href')).toContain('has_feedback=true');

    // Breakdown table has Feedback score & Rated requests columns, retention badge, neutral 0 vs unrated em-dash
    expect(target.querySelector('.breakdown-badges')?.textContent).toContain('Feedback: last 30 days');
    const headers = [...target.querySelectorAll('table thead th')].map((th) => th.textContent?.trim());
    expect(headers).toContain('Feedback score');
    expect(headers).toContain('Rated requests');

    const ratedLink = target.querySelector('a[aria-label="View rated requests for gpt-4o"]') as HTMLAnchorElement;
    expect(ratedLink?.textContent?.trim()).toBe('6');
    expect(ratedLink?.getAttribute('href')).toContain('has_feedback=true');
    expect(ratedLink?.getAttribute('href')).toContain('model=gpt-4o');

    // Neutral 0 renders as '0', while unrated-model renders '—'
    const rows = [...target.querySelectorAll('table tbody tr')];
    expect(rows[1].textContent).toContain('0');
    expect(rows[2].textContent).toContain('—');
    expect(target.querySelector('a[aria-label="View rated requests for unrated-model"]')).toBeNull();
  });
});
