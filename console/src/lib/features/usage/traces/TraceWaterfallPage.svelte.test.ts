import { flushSync, getAllContexts, mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountState } from '#test/mount.js';
import TraceWaterfallPage from './TraceWaterfallPage.svelte';

vi.mock('$app/paths', () => ({ resolve: (path: string) => (path.startsWith('/') ? path : `/${path}`) }));

const TRACE_ID = '0123456789abcdef0123456789abcdef';

describe('TraceWaterfallPage', () => {
  it('renders trace summary totals, truncation notice, nested waterfall, and row inspector', async () => {
    serve(
      routes({
        [`GET /api/v1/traces/${TRACE_ID}`]: () =>
          json({
            trace_id: TRACE_ID,
            trace_url: `https://jaeger.example/trace/${TRACE_ID}`,
            requests: [
              {
                id: 'req-1',
                trace_id: TRACE_ID,
                runtime_generation_id: 'gen-1',
                api_key_id: 'key-1',
                origin: 'caller',
                parent_request_id: null,
                route: 'agent-chat',
                operation: 'generation',
                surface: 'openai-chat',
                started_at: '2026-01-01T12:00:00.000Z',
                completed_at: '2026-01-01T12:00:00.800Z',
                status_code: 200,
                error_class: null,
                total_latency_ms: 800,
                first_byte_ms: 120,
                attempt_count: 1,
                input_tokens: 400,
                output_tokens: 150,
                cached_input_tokens: 50,
                cache_write_input_tokens: 0,
                estimated_cost: '0.0042',
                charge: '0.0050',
                currency: 'USD',
                unpriced: false,
                usage_complete: true,
                end_user_digest: '',
                payload_captured: false
              }
            ],
            spans: [
              {
                id: 'span-row-1',
                project_id: 'proj-1',
                api_key_id: 'key-1',
                trace_id: TRACE_ID,
                span_id: '1111111111111111',
                parent_span_id: null,
                run_id: 'run-99',
                attempt_id: null,
                started_nanos: '1767268800000000000',
                ended_nanos: '1767268800800000000',
                duration_ms: 800,
                category: 'invoke_agent',
                status: 1,
                input_tokens: null,
                output_tokens: null,
                http_status: null,
                attributes: {},
                received_at: '2026-01-01T12:00:01Z'
              },
              {
                id: 'span-row-2',
                project_id: 'proj-1',
                api_key_id: 'key-1',
                trace_id: TRACE_ID,
                span_id: '2222222222222222',
                parent_span_id: '1111111111111111',
                run_id: 'run-99',
                attempt_id: 'att-1',
                started_nanos: '1767268800150000000',
                ended_nanos: '1767268800450000000',
                duration_ms: 300,
                category: 'execute_tool',
                status: 2,
                input_tokens: 50,
                output_tokens: 20,
                http_status: 500,
                attributes: {},
                received_at: '2026-01-01T12:00:01Z'
              }
            ],
            totals: {
              request_count: 1,
              span_count: 650,
              error_count: 1,
              total_duration_ms: 800,
              input_tokens: 400,
              output_tokens: 150,
              cached_input_tokens: 50,
              estimated_cost: '0.0042',
              charge: '0.0050',
              currency: 'USD',
              unpriced: false
            },
            requests_truncated: false,
            spans_truncated: true,
            request_limit: 200,
            span_limit: 500
          })
      }),
      ['read', 'usage']
    );

    const { target, value: component } = mountState(({ target }) =>
      mount(TraceWaterfallPage, { target, props: { traceId: TRACE_ID }, context: getAllContexts() })
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      expect(target.querySelectorAll('.waterfall-row')).toHaveLength(3);
    });

    expect(target.textContent).toContain('800 ms');
    expect(target.textContent).toContain('400 in / 150 out');
    expect(target.textContent).toContain('1 error');
    expect(target.textContent).toContain('showing first 500 of 650 spans');
    expect(target.querySelector(`a[href="https://jaeger.example/trace/${TRACE_ID}"]`)).not.toBeNull();

    const toolRowBtn = target.querySelector<HTMLButtonElement>('[data-node-id="span-span-row-2"] .row-select');
    flushSync(() => toolRowBtn!.click());
    expect(target.textContent).toContain('2222222222222222');
    expect(target.querySelector('a[href="/activity/runs/run-99?span_id=span-row-2"]')).not.toBeNull();
  });
});
