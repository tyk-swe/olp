import { describe, expect, it } from 'vitest';
import { flushSync } from 'svelte';
import { routes, serve } from '#lib/session/test/transport.js';
import { mountWithState } from '#test/mount.js';
import type { UsageSummary } from '#lib/domain/usage/api.js';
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

  it('renders a seven-column breakdown table and expands inline secondary and diagnostic fields on toggle', () => {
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
      'Details'
    ]);

    const toggle = breakdownSection!.querySelector(
      'button[aria-label="Show details for chat-primary"]'
    ) as HTMLButtonElement | null;
    expect(toggle).not.toBeNull();
    expect(toggle!.getAttribute('aria-expanded')).toBe('false');
    expect(breakdownSection!.querySelector('tr.detail-row')).toBeNull();

    toggle!.click();
    flushSync();

    expect(toggle!.getAttribute('aria-expanded')).toBe('true');
    expect(toggle!.getAttribute('aria-label')).toBe('Hide details for chat-primary');

    const detailRow = breakdownSection!.querySelector('tr.detail-row');
    expect(detailRow).not.toBeNull();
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
    expect(breakdownSection!.querySelector('tr.detail-row')).toBeNull();
  });
});
