import { flushSync, getAllContexts, mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountState, mountWithState } from '#test/mount.js';
import TraceWaterfallPage from './TraceWaterfallPage.svelte';

let currentParams = $state<{ traceId?: string }>({});
let currentUrl = $state(new URL('http://console.test/traces/0123456789abcdef0123456789abcdef'));

vi.mock('$app/state', () => ({
  page: {
    get params() {
      return currentParams;
    },
    get url() {
      return currentUrl;
    }
  }
}));
vi.mock('$app/paths', () => ({ resolve: (path: string) => (path.startsWith('/') ? path : `/${path}`) }));

const { default: TraceDetailRoute } = await import('../../../../routes/(console)/traces/[traceId]/+page.svelte');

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

  it('remounts TraceWaterfallPage and WaterfallTimeline when traceId or projectId changes', async () => {
    const TRACE_A = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';
    const TRACE_B = 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb';

    const makeTracePayload = (traceId: string, projectId: string, rootSpanId: string, childSpanId: string) => ({
      trace_id: traceId,
      trace_url: null,
      requests: [],
      spans: [
        {
          id: 'shared-root',
          project_id: projectId,
          api_key_id: 'key-1',
          trace_id: traceId,
          span_id: rootSpanId,
          parent_span_id: null,
          run_id: null,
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
          id: 'shared-child',
          project_id: projectId,
          api_key_id: 'key-1',
          trace_id: traceId,
          span_id: childSpanId,
          parent_span_id: rootSpanId,
          run_id: null,
          attempt_id: null,
          started_nanos: '1767268800150000000',
          ended_nanos: '1767268800450000000',
          duration_ms: 300,
          category: 'execute_tool',
          status: 1,
          input_tokens: null,
          output_tokens: null,
          http_status: null,
          attributes: {},
          received_at: '2026-01-01T12:00:01Z'
        }
      ],
      totals: {
        request_count: 0,
        span_count: 2,
        error_count: 0,
        total_duration_ms: 800,
        input_tokens: 0,
        output_tokens: 0,
        cached_input_tokens: 0,
        estimated_cost: null,
        charge: null,
        currency: 'USD',
        unpriced: false
      },
      requests_truncated: false,
      spans_truncated: false,
      request_limit: 200,
      span_limit: 500
    });

    serve(
      (request) => {
        const url = new URL(request.url);
        const projectId = url.searchParams.get('project_id') ?? 'proj-1';
        if (url.pathname === `/api/v1/traces/${TRACE_A}`) {
          return json(makeTracePayload(TRACE_A, projectId, 'root-a-1111111111', 'child-a-2222222222'));
        }
        if (url.pathname === `/api/v1/traces/${TRACE_B}`) {
          const suffix = projectId === 'proj-2' ? 'p2' : 'p1';
          return json(makeTracePayload(TRACE_B, projectId, `root-b-${suffix}`, `child-b-${suffix}`));
        }
        return json({ title: 'not found' }, 404);
      },
      ['read', 'usage']
    );

    currentParams = { traceId: TRACE_A };
    currentUrl = new URL(`http://console.test/traces/${TRACE_A}?project_id=proj-1`);

    const { target } = mountWithState(TraceDetailRoute, {}, { attach: true });

    await eventually(() => {
      expect(target.querySelectorAll('.waterfall-row')).toHaveLength(2);
    });

    // Select the child node and collapse the root node in trace A.
    const childBtnA = target.querySelector<HTMLButtonElement>('[data-node-id="span-shared-child"] .row-select');
    flushSync(() => childBtnA!.click());
    expect(target.textContent).toContain('child-a-2222222222');

    const toggleBtnA = target.querySelector<HTMLButtonElement>('[data-node-id="span-shared-root"] .toggle-btn');
    flushSync(() => toggleBtnA!.click());
    expect(target.querySelectorAll('.waterfall-row')).toHaveLength(1);

    // Navigate to trace B: selection resets to root and collapsed state resets so both rows render.
    currentParams = { traceId: TRACE_B };
    currentUrl = new URL(`http://console.test/traces/${TRACE_B}?project_id=proj-1`);
    flushSync();

    await eventually(() => {
      expect(target.querySelectorAll('.waterfall-row')).toHaveLength(2);
      expect(target.textContent).toContain('root-b-p1');
    });
    expect(target.querySelector('[data-node-id="span-shared-root"] .row-select')?.getAttribute('aria-pressed')).toBe(
      'true'
    );

    // Select child and collapse root in trace B (proj-1), then change only project_id to proj-2.
    const childBtnB = target.querySelector<HTMLButtonElement>('[data-node-id="span-shared-child"] .row-select');
    flushSync(() => childBtnB!.click());
    expect(target.textContent).toContain('child-b-p1');

    const toggleBtnB = target.querySelector<HTMLButtonElement>('[data-node-id="span-shared-root"] .toggle-btn');
    flushSync(() => toggleBtnB!.click());
    expect(target.querySelectorAll('.waterfall-row')).toHaveLength(1);

    currentUrl = new URL(`http://console.test/traces/${TRACE_B}?project_id=proj-2`);
    flushSync();

    await eventually(() => {
      expect(target.querySelectorAll('.waterfall-row')).toHaveLength(2);
      expect(target.textContent).toContain('root-b-p2');
    });
    expect(target.querySelector('[data-node-id="span-shared-root"] .row-select')?.getAttribute('aria-pressed')).toBe(
      'true'
    );
  });

  it('shows Save to dataset in request inspector when local_payload_available is true and saves with trace provenance', async () => {
    const savedItems: Array<Record<string, unknown>> = [];
    serve(
      routes({
        [`GET /api/v1/traces/${TRACE_ID}`]: () =>
          json({
            trace_id: TRACE_ID,
            trace_url: null,
            requests: [
              {
                id: 'req-trace-1',
                trace_id: TRACE_ID,
                runtime_generation_id: 'gen-1',
                api_key_id: 'key-1',
                origin: 'caller',
                parent_request_id: null,
                route: 'support-chat',
                operation: 'generation',
                surface: 'openai-chat',
                started_at: '2026-01-01T12:00:00Z',
                completed_at: '2026-01-01T12:00:01Z',
                status_code: 200,
                error_class: null,
                total_latency_ms: 420,
                first_byte_ms: 110,
                attempt_count: 1,
                input_tokens: 100,
                output_tokens: 40,
                cached_input_tokens: 0,
                cache_write_input_tokens: 0,
                cache_write_5m_input_tokens: 0,
                cache_write_1h_input_tokens: 0,
                audio_input_tokens: 0,
                cached_audio_input_tokens: 0,
                audio_output_tokens: 0,
                image_input_tokens: 0,
                cached_image_input_tokens: 0,
                image_output_tokens: 0,
                training_tokens: 0,
                storage_byte_seconds: null,
                cache_token_seconds: null,
                cache_result: null,
                estimated_cost: '0.001',
                charge: '0.001',
                currency: 'USD',
                unpriced: false,
                usage_complete: true,
                end_user_digest: '',
                payload_captured: true,
                feedback_count: 0,
                feedback_score: null
              }
            ],
            spans: [],
            totals: {
              request_count: 1,
              span_count: 0,
              error_count: 0,
              total_duration_ms: 420,
              input_tokens: 100,
              output_tokens: 40,
              cached_input_tokens: 0,
              estimated_cost: '0.001',
              charge: '0.001',
              currency: 'USD',
              unpriced: false
            },
            requests_truncated: false,
            spans_truncated: false,
            request_limit: 200,
            span_limit: 500
          }),
        'GET /api/v1/requests/req-trace-1': () => json({ id: 'req-trace-1', local_payload_available: true }),
        'GET /api/v1/requests/req-trace-1/payload': () =>
          json({
            request_id: 'req-trace-1',
            policy_id: null,
            input: { prompt: 'Explain latency' },
            output: 'Latency is response time.',
            tool_calls: null,
            byte_size: 80,
            captured_at: '2026-01-01T12:00:01Z',
            expires_at: '2026-01-02T12:00:01Z'
          }),
        'GET /api/v1/evals/datasets': () => json({ items: [{ id: 'ds-trace', name: 'Trace Suite', item_count: 1 }] }),
        'GET /api/v1/projects': () => json({ items: [], next_cursor: null }),
        'POST /api/v1/evals/datasets/ds-trace/items': async (request: Request) => {
          savedItems.push((await request.json()) as Record<string, unknown>);
          return json({ id: 'item-trace-1' }, 201);
        }
      }),
      ['read', 'usage', 'configure', 'read_payloads']
    );

    const { target, value: component } = mountState(
      ({ target }) => mount(TraceWaterfallPage, { target, props: { traceId: TRACE_ID }, context: getAllContexts() }),
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      const btn = Array.from(target.querySelectorAll('button')).find(
        (b) => b.textContent?.trim() === 'Save to dataset'
      );
      expect(btn).toBeDefined();
    });

    const saveBtn = Array.from(target.querySelectorAll('button')).find(
      (b) => b.textContent?.trim() === 'Save to dataset'
    )!;
    saveBtn.click();

    await eventually(() => {
      const dialog = target.querySelector('[data-testid="save-to-dataset-dialog"]');
      expect(dialog).not.toBeNull();
      const textareas = dialog!.querySelectorAll<HTMLTextAreaElement>('textarea');
      expect(textareas[0]?.value).toBe('Explain latency');
      expect(textareas[1]?.value).toBe('Latency is response time.');
    });

    const submitBtn = Array.from(
      target.querySelector('[data-testid="save-to-dataset-dialog"]')!.querySelectorAll('button')
    ).find((b) => b.textContent?.trim() === 'Save test case')!;
    submitBtn.click();

    await eventually(() => expect(savedItems).toHaveLength(1));
    expect(savedItems[0]).toEqual({
      input: 'Explain latency',
      variables: {},
      expected_output: 'Latency is response time.',
      metadata: { source: 'trace', request_id: 'req-trace-1', trace_id: TRACE_ID, route: 'support-chat' }
    });
  });

  it('uses validated return query for PageHeader back link, shows project scope badge, and forwards trace_id and project_id in Matching requests', async () => {
    let requestedTraceUrl = '';
    serve(
      (request) => {
        const url = new URL(request.url);
        if (url.pathname === `/api/v1/traces/${TRACE_ID}`) {
          requestedTraceUrl = request.url;
          return json({
            trace_id: TRACE_ID,
            trace_url: null,
            requests: [],
            spans: [],
            totals: {
              request_count: 0,
              span_count: 0,
              error_count: 0,
              total_duration_ms: 0,
              input_tokens: 0,
              output_tokens: 0,
              cached_input_tokens: 0,
              estimated_cost: null,
              charge: null,
              currency: 'USD',
              unpriced: false
            },
            requests_truncated: false,
            spans_truncated: false,
            request_limit: 200,
            span_limit: 500
          });
        }
        return json({ title: 'not found' }, 404);
      },
      ['read', 'usage']
    );

    currentParams = { traceId: TRACE_ID };
    currentUrl = new URL(
      `http://console.test/traces/${TRACE_ID}?project_id=prod-gateway&return=${encodeURIComponent('view=traces&project_id=prod-gateway&status_class=errors')}`
    );

    const { target } = mountWithState(TraceDetailRoute, {}, { attach: true });

    await eventually(() => {
      expect(requestedTraceUrl).toContain('project_id=prod-gateway');
    });

    const backLink = target.querySelector<HTMLAnchorElement>('header a.back');
    expect(backLink?.textContent?.trim()).toBe('Back to traces');
    expect(backLink?.getAttribute('href')).toBe('/requests?view=traces&project_id=prod-gateway&status_class=errors');

    expect(target.querySelector('header .meta')?.textContent?.trim()).toBe('Project: prod-gateway');

    const matchingRequests = [...target.querySelectorAll<HTMLAnchorElement>('header .actions a')].find(
      (link) => link.textContent?.trim() === 'Matching requests'
    );
    expect(matchingRequests?.getAttribute('href')).toBe(`/requests?project_id=prod-gateway&trace_id=${TRACE_ID}`);

    // Reject external redirect attempts in return query and fall back to local /requests route.
    currentUrl = new URL(
      `http://console.test/traces/${TRACE_ID}?project_id=prod-gateway&return=${encodeURIComponent('https://evil.example/phish')}`
    );
    flushSync();

    const safeBackLink = target.querySelector<HTMLAnchorElement>('header a.back');
    expect(safeBackLink?.textContent?.trim()).toBe('Back to requests');
    expect(safeBackLink?.getAttribute('href')).toBe('/requests');
  });
});
