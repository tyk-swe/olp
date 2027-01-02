import { describe, expect, it } from 'vitest';
import { defaultUsageState } from './usageState.js';
import { usageBucketRequestsHref, usageFeedbackRequestsHref, usageRowRequestsHref } from './usageLinks.js';

describe('usageRowRequestsHref multi-tag drill-down', () => {
  const base = defaultUsageState(new Date('2026-04-02T12:00:00Z'));

  it('preserves multiple attribution tags, match mode, and session_id when drilling down by route or session', () => {
    const applied = {
      ...base,
      filters: {
        ...base.filters,
        session_id: 'sess-1',
        attribution: ['team=core', 'env=prod'],
        attribution_match: 'any' as const
      }
    };

    const routeHref = usageRowRequestsHref('route', 'chat-prod', applied)!;
    const routeParams = new URLSearchParams(routeHref.split('?')[1]);
    expect(routeParams.get('route')).toBe('chat-prod');
    expect(routeParams.get('session_id')).toBe('sess-1');
    expect(routeParams.getAll('attribution')).toEqual(['team=core', 'env=prod']);
    expect(routeParams.get('attribution_match')).toBe('any');

    const bucketHref = usageBucketRequestsHref(base.filters.start, 'hour', applied, { errorsOnly: true });
    const bucketParams = new URLSearchParams(bucketHref.split('?')[1]);
    expect(bucketParams.get('status_class')).toBe('errors');
    expect(bucketParams.get('session_id')).toBe('sess-1');
    expect(bucketParams.getAll('attribution')).toEqual(['team=core', 'env=prod']);
    expect(bucketParams.get('attribution_match')).toBe('any');

    const sessionHref = usageRowRequestsHref('session', 'sess-2', applied)!;
    const sessionParams = new URLSearchParams(sessionHref.split('?')[1]);
    expect(sessionParams.get('session_id')).toBe('sess-2');
    expect(sessionParams.getAll('attribution')).toEqual(['team=core', 'env=prod']);
    expect(sessionParams.get('attribution_match')).toBe('any');
  });

  it('updates the breakdown attribution key value while keeping other active tags and session_id', () => {
    const applied = {
      ...base,
      dimension: 'attribution' as const,
      filters: {
        ...base.filters,
        session_id: 'sess-9',
        attribution_key: 'team',
        attribution: ['team', 'env=prod'],
        attribution_match: 'all' as const
      }
    };

    const href = usageRowRequestsHref('attribution', 'finops', applied)!;
    const params = new URLSearchParams(href.split('?')[1]);
    expect(params.get('session_id')).toBe('sess-9');
    expect(params.getAll('attribution')).toEqual(['env=prod', 'team=finops']);
  });

  it('offers no drill-down for rows the request list cannot filter to', () => {
    expect(usageRowRequestsHref('end_user', 'digest-1', base)).toBeNull();
    expect(usageRowRequestsHref('model_family', 'claude', base)).toBeNull();
    expect(usageRowRequestsHref('estimate_provenance', 'vendor', base)).toBeNull();
    expect(usageRowRequestsHref('provider', 'unconfigured', base)).toBeNull();
    expect(usageRowRequestsHref('provider', 'prov-1', base)).toContain('provider_id=prov-1');
  });

  it('adds has_feedback=true for feedback summary, breakdown row, and bucket drill-downs', () => {
    const applied = { ...base, filters: { ...base.filters, route: 'chat-prod', model: 'gpt-4o' } };

    const summaryHref = usageFeedbackRequestsHref(applied);
    const summaryParams = new URLSearchParams(summaryHref.split('?')[1]);
    expect(summaryParams.get('has_feedback')).toBe('true');
    expect(summaryParams.get('route')).toBe('chat-prod');
    expect(summaryParams.get('model')).toBe('gpt-4o');

    const rowHref = usageRowRequestsHref('model', 'claude-sonnet-4', applied, { ratedOnly: true })!;
    const rowParams = new URLSearchParams(rowHref.split('?')[1]);
    expect(rowParams.get('has_feedback')).toBe('true');
    expect(rowParams.get('model')).toBe('claude-sonnet-4');

    const bucketHref = usageBucketRequestsHref(base.filters.start, 'hour', applied, { ratedOnly: true });
    const bucketParams = new URLSearchParams(bucketHref.split('?')[1]);
    expect(bucketParams.get('has_feedback')).toBe('true');
    expect(bucketParams.get('route')).toBe('chat-prod');
  });
});
