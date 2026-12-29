import { describe, expect, it } from 'vitest';
import {
  applyUsageDraft,
  defaultUsageState,
  readUsageState,
  USAGE_CHART_METRICS,
  usageDraft,
  usageProblem,
  usageSearch
} from './usageState.js';

const now = new Date('2025-04-02T12:00:00Z');
const defaultState = defaultUsageState(now);

describe('usage report filters', () => {
  it('retains invalid link input so the user can correct it', () => {
    const state = readUsageState(
      new URLSearchParams({ start: 'invalid', dimension: 'unknown', granularity: 'unknown' }),
      defaultState
    );

    expect(state.filters.start).toBe('invalid');
    expect(state.filters.end).toBe(defaultState.filters.end);
    expect(state.dimension).toBe('route');
    expect(state.granularity).toBe('hour');
    expect(usageProblem(state)).toBe('Enter valid start and end times.');
  });

  it.each([
    { fields: { start: 'invalid' }, error: 'Enter valid start and end times.' },
    { fields: { start: defaultState.filters.end }, error: 'End must be after start.' },
    { fields: { attribution_value: 'team' }, error: 'An attribution value needs its attribution key.' },
    {
      fields: { session_id: 'one', attribution_key: 'session', attribution_value: 'two' },
      error: 'The session filter conflicts with the attribution value.'
    }
  ])('rejects invalid filters: $error', ({ fields, error }) => {
    expect(usageProblem({ ...defaultState, filters: { ...defaultState.filters, ...fields } })).toBe(error);
  });

  it('allows combining session_id with non-session attribution filters', () => {
    expect(
      usageProblem({
        ...defaultState,
        filters: {
          ...defaultState.filters,
          session_id: 'sess-1',
          attribution: ['team=core', 'env=prod'],
          attribution_match: 'any'
        }
      })
    ).toBeNull();
  });

  it('requires an explicit attribution key when multiple attribution tags are active for an attribution breakdown', () => {
    expect(usageProblem({ ...defaultState, dimension: 'attribution' })).toBe(
      'The attribution breakdown needs an attribution key.'
    );
    expect(
      usageProblem({
        ...defaultState,
        dimension: 'attribution',
        filters: { ...defaultState.filters, attribution: ['team=core', 'env=prod'] }
      })
    ).toBe('The attribution breakdown needs an attribution key.');
    expect(
      usageProblem({
        ...defaultState,
        dimension: 'attribution',
        filters: { ...defaultState.filters, attribution_key: 'team', attribution: ['team=core', 'env=prod'] }
      })
    ).toBeNull();
    expect(
      usageProblem({
        ...defaultState,
        dimension: 'attribution',
        filters: { ...defaultState.filters, attribution_key: 'team', attribution_value: 'docs' }
      })
    ).toBeNull();
  });

  it('round-trips all chart metrics through URL query parameters and preserves metric across filter edits', () => {
    for (const metric of USAGE_CHART_METRICS) {
      const search = usageSearch({ ...defaultState, metric });
      const parsed = readUsageState(new URLSearchParams(search), defaultState);
      expect(parsed.metric).toBe(metric);
    }

    const unknown = readUsageState(new URLSearchParams({ metric: 'invalid' }), defaultState);
    expect(unknown.metric).toBe('requests');

    const appliedLatency = { ...defaultState, metric: 'latency' as const };
    const updated = applyUsageDraft({ ...usageDraft(appliedLatency), route: 'chat-prod' }, appliedLatency);
    expect(updated.metric).toBe('latency');
    expect(updated.filters.route).toBe('chat-prod');

    const feedbackSearch = usageSearch({ ...defaultState, metric: 'feedback' });
    expect(new URLSearchParams(feedbackSearch).get('metric')).toBe('feedback');
    expect(readUsageState(new URLSearchParams(feedbackSearch), defaultState).metric).toBe('feedback');
  });
});
