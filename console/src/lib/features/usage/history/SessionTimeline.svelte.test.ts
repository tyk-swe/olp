import { getAllContexts, mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import type { RequestListItem } from '#lib/domain/requests/api.js';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, mountState } from '#test/mount.js';
import SessionTimeline from './SessionTimeline.svelte';

const TRACE_ID = 'abcdef0123456789abcdef0123456789';

const pageItems: RequestListItem[] = [
  {
    id: 'req-1',
    trace_id: TRACE_ID,
    session_id: 'sess-42',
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
    total_latency_ms: 400,
    first_byte_ms: 100,
    attempt_count: 1,
    input_tokens: 100,
    output_tokens: 50,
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
    estimated_cost: '0.0010',
    charge: '0.0012',
    currency: 'USD',
    unpriced: false,
    usage_complete: true,
    end_user_digest: '',
    payload_captured: false,
    feedback_count: 0
  }
];

describe('SessionTimeline', () => {
  it('renders a compact session summary strip without duplicating request rows and triggers Clear session', async () => {
    const onClear = vi.fn();
    serve(
      routes({
        'GET /api/v1/sessions/sess-42/summary': () =>
          json({
            session_id: 'sess-42',
            request_count: 12,
            error_count: 2,
            total_latency_ms: 9600,
            avg_latency_ms: 800,
            max_latency_ms: 1600,
            wall_duration_ms: 45000,
            first_started_at: '2026-01-01T12:00:00Z',
            last_completed_at: '2026-01-01T12:00:45Z',
            input_tokens: 5400,
            output_tokens: 1800,
            cached_input_tokens: 300,
            cache_write_input_tokens: 0,
            estimated_cost: '0.1250',
            charge: '0.1500',
            currency: 'USD',
            unpriced_count: 0
          })
      }),
      ['read', 'usage']
    );

    const { target, value: component } = mountState(({ target }) =>
      mount(SessionTimeline, {
        target,
        props: { items: pageItems, sessionId: 'sess-42', applied: { session_id: 'sess-42' }, onClear },
        context: getAllContexts()
      })
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      expect(target.textContent?.replace(/\s+/g, ' ')).toContain('Showing 1 of 12');
    });

    expect(target.textContent).toContain('sess-42');
    expect(target.textContent).toContain('12 requests');
    expect(target.textContent).toContain('2 errors');
    expect(target.textContent).toContain('Total 9.60 s');
    expect(target.textContent).toContain('Avg 800 ms');
    expect(target.textContent).toContain('5,400 in / 1,800 out');
    expect(target.textContent).toContain('$0.13');
    expect(target.querySelector('ol.session-list')).toBeNull();

    clickButton(target, 'Clear session');
    expect(onClear).toHaveBeenCalledTimes(1);
  });

  it('renders Back to sessions link alongside Clear session when backHref is provided', async () => {
    const onClear = vi.fn();
    serve(
      routes({
        'GET /api/v1/sessions/sess-42/summary': () =>
          json({
            session_id: 'sess-42',
            request_count: 1,
            error_count: 0,
            total_latency_ms: 400,
            avg_latency_ms: 400,
            max_latency_ms: 400,
            input_tokens: 100,
            output_tokens: 50,
            cached_input_tokens: 0,
            cache_write_input_tokens: 0,
            estimated_cost: '0.0010',
            currency: 'USD',
            unpriced_count: 0
          })
      }),
      ['read', 'usage']
    );

    const backHref = '/requests?view=sessions&project_id=proj-1&route=support-chat';
    const { target, value: component } = mountState(({ target }) =>
      mount(SessionTimeline, {
        target,
        props: { items: pageItems, sessionId: 'sess-42', applied: { session_id: 'sess-42' }, backHref, onClear },
        context: getAllContexts()
      })
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      expect(target.textContent).toContain('1 request');
    });

    const backLink = target.querySelector<HTMLAnchorElement>(`.session-actions a[href="${backHref}"]`);
    expect(backLink?.textContent?.trim()).toBe('Back to sessions');
    clickButton(target, 'Clear session');
    expect(onClear).toHaveBeenCalledTimes(1);
  });

  it('forwards the list filters to the session summary endpoint', async () => {
    const requestedUrls: URL[] = [];
    serve(
      routes({
        'GET /api/v1/sessions/sess-42/summary': (request) => {
          requestedUrls.push(new URL(request.url));
          return json({
            session_id: 'sess-42',
            request_count: 1,
            error_count: 0,
            total_latency_ms: 400,
            avg_latency_ms: 400,
            max_latency_ms: 400,
            wall_duration_ms: 1000,
            first_started_at: '2026-01-01T12:00:00Z',
            last_completed_at: '2026-01-01T12:00:01Z',
            input_tokens: 100,
            output_tokens: 50,
            cached_input_tokens: 0,
            cache_write_input_tokens: 0,
            estimated_cost: '0.0010',
            charge: '0.0012',
            currency: 'USD',
            unpriced_count: 0
          });
        }
      }),
      ['read', 'usage']
    );

    const { target, value: component } = mountState(({ target }) =>
      mount(SessionTimeline, {
        target,
        props: {
          items: pageItems,
          sessionId: 'sess-42',
          applied: {
            session_id: 'sess-42',
            trace_id: TRACE_ID,
            search: 'invoice',
            has_payload: true,
            guardrail_id: 'pii',
            guardrail_outcome: 'blocked'
          }
        },
        context: getAllContexts()
      })
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      expect(target.textContent).toContain('1 request');
    });

    expect(requestedUrls).toHaveLength(1);
    const params = requestedUrls[0].searchParams;
    expect(params.get('trace_id')).toBe(TRACE_ID);
    expect(params.get('search')).toBe('invoice');
    expect(params.get('has_payload')).toBe('true');
    expect(params.get('guardrail_id')).toBe('pii');
    expect(params.get('guardrail_outcome')).toBe('blocked');
    expect(params.has('route')).toBe(false);
    expect(target.textContent).not.toContain('Showing ');
  });

  it('shows an inline Try again button on summary error and refetches on click', async () => {
    let attempts = 0;
    serve(
      routes({
        'GET /api/v1/sessions/sess-42/summary': () => {
          attempts += 1;
          if (attempts === 1) {
            return problem(400, 'Search requires a narrower filter window.');
          }
          return json({
            session_id: 'sess-42',
            request_count: 4,
            error_count: 1,
            total_latency_ms: 2400,
            avg_latency_ms: 600,
            max_latency_ms: 900,
            wall_duration_ms: 8000,
            first_started_at: '2026-01-01T12:00:00Z',
            last_completed_at: '2026-01-01T12:00:08Z',
            input_tokens: 800,
            output_tokens: 200,
            cached_input_tokens: 0,
            cache_write_input_tokens: 0,
            estimated_cost: '0.0200',
            charge: '0.0250',
            currency: 'USD',
            unpriced_count: 0
          });
        }
      }),
      ['read', 'usage']
    );

    const { target, value: component } = mountState(({ target }) =>
      mount(SessionTimeline, {
        target,
        props: { items: pageItems, sessionId: 'sess-42', applied: { session_id: 'sess-42', search: 'timeout' } },
        context: getAllContexts()
      })
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      expect(target.textContent).toContain('Search requires a narrower filter window.');
    });

    clickButton(target, 'Try again');

    await eventually(() => {
      expect(target.textContent?.replace(/\s+/g, ' ')).toContain('Showing 1 of 4');
    });

    expect(attempts).toBe(2);
    expect(target.textContent).toContain('4 requests');
    expect(target.textContent).toContain('1 error');
  });
});
