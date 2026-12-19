import { afterEach, describe, expect, it, vi } from 'vitest';
import { exportSink } from './test/fixtures';
import { sinkSettingsSummary, streamState, streamStatuses } from './presentation';

const sink = exportSink();

afterEach(() => vi.useRealTimers());

describe('export sink presentation', () => {
  it('shows stream status for pending deliveries and failures', () => {
    const status = [{ stream: 'audit', pending: 2, pending_error_codes: ['timeout'] }];
    expect(streamStatuses({ ...sink, status })).toEqual(status);
    expect(streamStatuses(sink)).toEqual([]);
    expect(streamState({})).toBe('unknown');
    expect(streamState({ pending: 0, pending_error_codes: ['old-error'] })).toBe('idle');
    expect(streamState({ pending: 2 })).toBe('pending');
    expect(streamState(status[0])).toBe('failing');
  });

  it('summarizes the settings relevant to each delivery format', () => {
    expect(sinkSettingsSummary(sink)).toBe('');
    expect(
      sinkSettingsSummary({ ...sink, format: 'csv_gzip', settings: { cost_basis: 'charge', start_date: '2026-01-01' } })
    ).toBe('Cost basis: charge · from 2026-01-01');
    expect(sinkSettingsSummary({ ...sink, format: 'csv_gzip' })).toBe('Cost basis: cost');
    expect(sinkSettingsSummary({ ...sink, format: 'cloudevents', settings: { source: 'gateway' } })).toBe(
      'Source: gateway'
    );
    expect(
      sinkSettingsSummary({
        ...sink,
        format: 'stripe',
        settings: { event_name: 'tokens', value: 'amount', customers: { first: 'customer-1' } }
      })
    ).toBe('Meter: tokens (amount) · 1 customer');
    expect(sinkSettingsSummary({ ...sink, format: 'stripe', settings: {} })).toBe('Meter:  () · 0 customers');
  });
});
