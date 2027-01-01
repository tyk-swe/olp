import { getAllContexts, mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import type { RequestDetail } from '#lib/features/usage/history/api.js';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { labelContentNameMismatches } from '#test/a11y.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountState } from '#test/mount.js';
import RequestFacts from './RequestFacts.svelte';

vi.mock('$app/paths', () => ({ resolve: (path: string) => (path.startsWith('/') ? path : `/${path}`) }));

const TRACE_ID = '0123456789abcdef0123456789abcdef';

describe('RequestFacts trace links', () => {
  it('links trace_id to the in-console trace waterfall and keeps trace_url as a secondary external link', () => {
    serve(() => json({ items: [] }), ['read', 'usage']);
    const data = {
      id: 'req-trace-1',
      trace_id: TRACE_ID,
      trace_url: `https://traces.example/trace/${TRACE_ID}`,
      runtime_generation_id: 'gen-1',
      api_key_id: null,
      origin: 'caller',
      parent_request_id: null,
      route: 'support-chat',
      operation: 'generation',
      surface: 'openai-chat',
      started_at: '2026-01-01T12:00:00Z',
      completed_at: '2026-01-01T12:00:01Z',
      status_code: 200,
      error_class: null,
      total_latency_ms: 350,
      first_byte_ms: 80,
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
      estimated_cost: '0.0010',
      charge: null,
      currency: 'USD',
      unpriced: false,
      usage_complete: true,
      end_user_digest: '',
      payload_captured: false,
      container_sessions: {},
      attribution: {},
      guardrail_decisions: [],
      attempts: []
    } as unknown as RequestDetail;

    const { target, value: component } = mountState(({ target }) =>
      mount(RequestFacts, { target, props: { data }, context: getAllContexts() })
    );
    onTestFinished(() => unmount(component));

    const inConsoleLink = target.querySelector<HTMLAnchorElement>(`a[href="/traces/${TRACE_ID}"]`);
    expect(inConsoleLink).not.toBeNull();
    expect(inConsoleLink?.textContent?.trim()).toBe(TRACE_ID);

    const externalLink = target.querySelector<HTMLAnchorElement>(`a[href="https://traces.example/trace/${TRACE_ID}"]`);
    expect(externalLink).not.toBeNull();
    expect(externalLink?.textContent?.trim()).toBe('External trace');
    expect(externalLink?.target).toBe('_blank');
    expect(externalLink?.rel).toBe('noreferrer');

    const idMeta = externalLink?.closest('.id-meta');
    expect(idMeta).not.toBeNull();
    expect(idMeta?.querySelector('button')?.textContent).toContain('Copy ID');
  });

  it('omits the external trace link inside .id-meta when trace_url is absent', () => {
    serve(() => json({ items: [] }), ['read', 'usage']);
    const data = {
      id: 'req-trace-2',
      trace_id: TRACE_ID,
      trace_url: null,
      runtime_generation_id: 'gen-1',
      api_key_id: null,
      origin: 'caller',
      parent_request_id: null,
      route: 'support-chat',
      operation: 'generation',
      surface: 'openai-chat',
      started_at: '2026-01-01T12:00:00Z',
      completed_at: '2026-01-01T12:00:01Z',
      status_code: 200,
      error_class: null,
      total_latency_ms: 350,
      first_byte_ms: 80,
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
      estimated_cost: '0.0010',
      charge: null,
      currency: 'USD',
      unpriced: false,
      usage_complete: true,
      end_user_digest: '',
      payload_captured: false,
      container_sessions: {},
      attribution: {},
      guardrail_decisions: [],
      attempts: []
    } as unknown as RequestDetail;

    const { target, value: component } = mountState(({ target }) =>
      mount(RequestFacts, { target, props: { data }, context: getAllContexts() })
    );
    onTestFinished(() => unmount(component));

    const idMeta = target.querySelector('.id-meta');
    expect(idMeta).not.toBeNull();
    expect(idMeta?.querySelector('button')?.textContent).toContain('Copy ID');
    expect(idMeta?.querySelector('a')).toBeNull();
  });
});

describe('RequestFacts capture retention status', () => {
  const baseDetail = {
    id: 'req-cap-1',
    runtime_generation_id: 'gen-1',
    api_key_id: null,
    origin: 'caller',
    parent_request_id: null,
    route: 'support-chat',
    operation: 'generation',
    surface: 'openai-chat',
    started_at: '2026-01-01T12:00:00Z',
    completed_at: '2026-01-01T12:00:01Z',
    status_code: 200,
    error_class: null,
    total_latency_ms: 350,
    first_byte_ms: 80,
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
    estimated_cost: '0.0010',
    charge: null,
    currency: 'USD',
    unpriced: false,
    usage_complete: true,
    end_user_digest: '',
    container_sessions: {},
    attribution: {},
    guardrail_decisions: [],
    attempts: [],
    feedback: []
  };

  it.each([
    [
      'locally retained',
      { payload_captured: true, local_payload_available: true, local_payload_expires_at: '2026-01-02T12:00:00Z' },
      'Locally retained'
    ],
    [
      'expired local retention',
      { payload_captured: true, local_payload_available: false, local_payload_expires_at: '2026-01-01T13:00:00Z' },
      'Local retention expired'
    ],
    [
      'queued for external sink only',
      { payload_captured: true, local_payload_available: false, local_payload_expires_at: null },
      'Capture queued'
    ],
    [
      'not captured',
      { payload_captured: false, local_payload_available: false, local_payload_expires_at: null },
      'Not captured'
    ]
  ])('renders %s status accurately', (_name, patch, expectedText) => {
    serve(() => json({ items: [] }), ['read', 'usage']);
    const data = { ...baseDetail, ...patch } as unknown as RequestDetail;
    const { target, value: component } = mountState(({ target }) =>
      mount(RequestFacts, { target, props: { data }, context: getAllContexts() })
    );
    onTestFinished(() => unmount(component));

    expect(target.textContent).toContain(expectedText);
  });
});

describe('RequestFacts feedback notes, edit, and delete', () => {
  const feedbackId = 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee';
  const requestWithFeedback = {
    id: 'req-fb-1',
    runtime_generation_id: 'gen-1',
    api_key_id: null,
    origin: 'caller',
    parent_request_id: null,
    route: 'support-chat',
    operation: 'generation',
    surface: 'openai-chat',
    started_at: '2026-01-01T12:00:00Z',
    completed_at: '2026-01-01T12:00:01Z',
    status_code: 200,
    error_class: null,
    total_latency_ms: 350,
    first_byte_ms: 80,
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
    estimated_cost: '0.0010',
    charge: null,
    currency: 'USD',
    unpriced: false,
    usage_complete: true,
    end_user_digest: '',
    payload_captured: false,
    container_sessions: {},
    attribution: {},
    guardrail_decisions: [],
    attempts: [],
    feedback_count: 1,
    feedback_score: -1,
    feedback: [
      {
        id: feedbackId,
        request_id: 'req-fb-1',
        value: -1,
        weight: 0.5,
        source: 'console',
        metadata: { text: 'Hallucinated cancellation fee', category: 'hallucination', severity: 'high' },
        created_at: '2026-01-01T12:05:00Z'
      }
    ]
  } as unknown as RequestDetail;

  it('renders feedback comments and tags and supports inline edit and delete confirmation', async () => {
    const patches: Array<Record<string, unknown>> = [];
    let deleteCount = 0;

    serve(
      routes({
        'GET /api/v1/routes': () => json({ items: [] }),
        [`PATCH /api/v1/feedback/${feedbackId}`]: async (request: Request) => {
          const body = (await request.json()) as Record<string, unknown>;
          patches.push(body);
          return json({
            id: feedbackId,
            request_id: 'req-fb-1',
            value: body.value,
            weight: body.weight,
            source: 'console',
            metadata: body.metadata,
            created_at: '2026-01-01T12:05:00Z'
          });
        },
        [`DELETE /api/v1/feedback/${feedbackId}`]: () => {
          deleteCount += 1;
          return new Response(null, { status: 204 });
        }
      }),
      ['read', 'usage']
    );

    const { target, value: component } = mountState(
      ({ target }) => mount(RequestFacts, { target, props: { data: requestWithFeedback }, context: getAllContexts() }),
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    expect(labelContentNameMismatches(target)).toEqual([]);
    expect(target.textContent).toContain('Hallucinated cancellation fee');
    expect(target.textContent).toContain('category: hallucination');
    expect(target.textContent).toContain('severity: high');

    // Inline edit flow
    clickButton(target, 'Edit');
    const scoreInput = target.querySelector<HTMLInputElement>('input[name="edit_feedback_value"]');
    const weightInput = target.querySelector<HTMLInputElement>('input[name="edit_feedback_weight"]');
    const commentInput = target.querySelector<HTMLTextAreaElement>('textarea[name="edit_feedback_comment"]');
    expect(scoreInput?.value).toBe('-1');
    expect(weightInput?.value).toBe('0.5');
    expect(commentInput?.value).toBe('Hallucinated cancellation fee');

    scoreInput!.value = '3';
    scoreInput!.dispatchEvent(new Event('input', { bubbles: true }));
    commentInput!.value = 'Revised after reviewing policy';
    commentInput!.dispatchEvent(new Event('input', { bubbles: true }));

    clickButton(target, 'Save changes');
    await eventually(() => {
      expect(patches).toHaveLength(1);
      const delBtn = findButton(target, 'Delete');
      expect(delBtn).toBeDefined();
      expect(delBtn?.disabled).toBe(false);
    });
    expect(patches[0]).toEqual({
      value: 3,
      metadata: { category: 'hallucination', severity: 'high', text: 'Revised after reviewing policy' }
    });

    // Delete confirmation flow
    clickButton(target, 'Delete');
    await eventually(() => {
      expect(document.body.textContent).toContain('Delete feedback?');
    });
    clickButton(document.body, 'Delete feedback');
    await eventually(() => {
      expect(deleteCount).toBe(1);
    });
  });

  it('surfaces inline error alerts when edit or delete fails and hides actions without usage permission', async () => {
    serve(
      routes({
        'GET /api/v1/routes': () => json({ items: [] }),
        [`DELETE /api/v1/feedback/${feedbackId}`]: () =>
          json({ title: 'Feedback entry not found', detail: 'The feedback entry does not exist.', status: 404 }, 404)
      }),
      ['read', 'usage']
    );

    const { target, value: component } = mountState(
      ({ target }) => mount(RequestFacts, { target, props: { data: requestWithFeedback }, context: getAllContexts() }),
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    clickButton(target, 'Delete');
    await eventually(() => {
      expect(document.body.textContent).toContain('Delete feedback?');
    });
    clickButton(document.body, 'Delete feedback');
    await eventually(() => {
      expect(target.querySelector('[role="alert"]')?.textContent).toContain('The feedback entry does not exist.');
    });

    // Without usage permission, edit and delete controls are hidden.
    serve(routes({ 'GET /api/v1/routes': () => json({ items: [] }) }), ['read']);
    const { target: readOnlyTarget, value: readOnlyComponent } = mountState(
      ({ target }) => mount(RequestFacts, { target, props: { data: requestWithFeedback }, context: getAllContexts() }),
      { attach: true }
    );
    onTestFinished(() => unmount(readOnlyComponent));

    expect(readOnlyTarget.textContent).toContain('Hallucinated cancellation fee');
    expect(findButton(readOnlyTarget, 'Edit')).toBeUndefined();
    expect(findButton(readOnlyTarget, 'Delete')).toBeUndefined();
  });
});
