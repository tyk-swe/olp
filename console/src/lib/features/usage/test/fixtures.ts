import type { UsageCompleteness } from '../usage';

export function usageCompleteness(overrides: Partial<UsageCompleteness> = {}): UsageCompleteness {
  return {
    complete: true,
    coverage: { approximate: false, range_complete: true, excluded_partial_aggregate_boundaries: 0 },
    request_count: 1,
    priced_count: 1,
    unpriced_count: 0,
    incomplete_count: 0,
    request_metadata_gap_events: 0,
    uncertain_request_metadata_gap_count: 0,
    request_metadata_consumer: { state: 'healthy', lag_events: 0, pending_events: 0 },
    ...overrides
  };
}
