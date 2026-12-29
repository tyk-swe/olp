import { flushSync } from 'svelte';
import { describe, expect, it } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState } from '#test/mount.js';
import GuardrailAnalytics from './GuardrailAnalytics.svelte';

const baseOutcomes = {
  passed: 80,
  blocked: 2,
  redacted: 3,
  masked: 1,
  annotated: 0,
  monitored: 10,
  failed_open: 2,
  failed_closed: 1,
  skipped: 1
};

describe('GuardrailAnalytics', () => {
  it('renders summary metrics, retention coverage banner, and Request Explorer drill-down links', async () => {
    const requested: URL[] = [];
    serve(
      (request) => {
        const url = new URL(request.url);
        requested.push(url);
        if (url.pathname === '/api/v1/usage/guardrails') {
          return json({
            summary: {
              evaluated_request_count: 100,
              decision_count: 100,
              triggered_count: 16,
              triggered_request_count: 14,
              trigger_rate: 0.14,
              mean_latency_ms: 12.4,
              p50_latency_ms: 9.0,
              p95_latency_ms: 28.0,
              outcomes: baseOutcomes
            },
            items: [
              {
                bucket: '2026-06-14T00:00:00Z',
                evaluated_request_count: 50,
                decision_count: 50,
                triggered_count: 8,
                triggered_request_count: 7,
                trigger_rate: 0.14,
                mean_latency_ms: 11.0,
                p50_latency_ms: 8.0,
                p95_latency_ms: 24.0,
                outcomes: baseOutcomes
              }
            ],
            coverage: { range_complete: false, retention_days: 30, retained_since: '2026-05-16T00:00:00Z' }
          });
        }
        if (url.pathname === '/api/v1/usage/guardrails/breakdown') {
          return json({
            items: [
              {
                dimension: 'pii-check',
                evaluated_request_count: 100,
                decision_count: 100,
                triggered_count: 16,
                triggered_request_count: 14,
                trigger_rate: 0.14,
                mean_latency_ms: 12.4,
                p50_latency_ms: 9.0,
                p95_latency_ms: 28.0,
                outcomes: baseOutcomes
              }
            ],
            coverage: { range_complete: false, retention_days: 30, retained_since: '2026-05-16T00:00:00Z' }
          });
        }
        return json({ items: [] });
      },
      ['usage', 'read']
    );

    const { target } = mountWithState(GuardrailAnalytics, {
      definitions: [
        {
          id: 'pii-check',
          project_id: 'proj-1',
          name: 'PII Monitor',
          type: 'builtin.regex',
          configuration: {},
          timeout_ms: 1000,
          on_error: 'fail_open',
          revision: 1,
          revision_id: 'rev-1',
          etag: 'etag-1',
          retired_at: null
        }
      ]
    });

    await eventually(() => {
      expect(target.textContent).toContain('Guardrail analytics covers the last 30 days');
      expect(target.textContent).toContain('PII Monitor');
      expect(target.textContent).toContain('14%');
      expect(target.textContent).toContain('28 ms');
    });

    const monitoredTile = target.querySelector<HTMLAnchorElement>(
      'a.outcome-tile[href*="guardrail_outcome=monitored"]'
    );
    expect(monitoredTile).toBeTruthy();
    expect(monitoredTile?.getAttribute('href')).toContain('started_after=');
    expect(monitoredTile?.getAttribute('href')).toContain('started_before=');

    const checkLink = target.querySelector<HTMLAnchorElement>('a.drilldown-link[href*="guardrail_id=pii-check"]');
    expect(checkLink).toBeTruthy();
    expect(checkLink?.textContent).toContain('PII Monitor');

    const checkMonitoredPill = target.querySelector<HTMLAnchorElement>(
      'a.outcome-pill-link[href*="guardrail_id=pii-check"][href*="guardrail_outcome=monitored"]'
    );
    expect(checkMonitoredPill).toBeTruthy();

    // Switch breakdown dimension to Outcome and verify a new breakdown request is made.
    const outcomeRadio = target.querySelector<HTMLInputElement>(
      'input[name="guardrail_breakdown_dimension"][value="outcome"]'
    );
    expect(outcomeRadio).toBeTruthy();
    outcomeRadio!.checked = true;
    outcomeRadio!.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    await eventually(() => {
      expect(
        requested.some(
          (url) =>
            url.pathname === '/api/v1/usage/guardrails/breakdown' && url.searchParams.get('dimension') === 'outcome'
        )
      ).toBe(true);
    });

    const category = target.querySelector<HTMLInputElement>(
      'input[name="guardrail_breakdown_dimension"][value="category"]'
    )!;
    category.checked = true;
    category.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    await eventually(() => {
      expect(target.querySelector('.outcome-pills')).toBeTruthy();
      expect(target.querySelector('.outcome-pills a')).toBeNull();
      expect(target.querySelector('a.drilldown-link')).toBeNull();
    });
  });
});
