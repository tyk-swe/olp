import { getAllContexts, mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { assertInvalidFieldLinkage, labelContentNameMismatches } from '#test/a11y.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountState, setFieldValue } from '#test/mount.js';
import RequestDetailActions from './RequestDetailActions.svelte';
import type { RequestDetail } from './api.js';

vi.mock('$app/paths', () => ({ resolve: (path: string) => (path.startsWith('/') ? path : `/${path}`) }));

const sampleDetail: RequestDetail = {
  id: '123e4567-e89b-12d3-a456-426614174000',
  trace_id: '0123456789abcdef0123456789abcdef',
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
  input_tokens: 120,
  output_tokens: 45,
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
  estimated_cost: '0.0012',
  charge: '0.0015',
  currency: 'USD',
  unpriced: false,
  usage_complete: true,
  end_user_digest: '',
  payload_captured: false,
  feedback_count: 0,
  feedback_score: null,
  feedback: [],
  attribution: {},
  attempts: []
};

describe('RequestDetailActions feedback controls', () => {
  it('submits +1, -1, and weighted feedback via the request feedback API', async () => {
    const received: Array<{ value: number; weight?: number; source?: string }> = [];
    serve(
      routes({
        'GET /api/v1/routes': () => json({ items: [] }),
        'POST /api/v1/requests/123e4567-e89b-12d3-a456-426614174000/feedback': async (request: Request) => {
          const body = (await request.json()) as { value: number; weight?: number; source?: string };
          received.push(body);
          return json(
            {
              id: 'fb-1',
              request_id: sampleDetail.id,
              value: body.value,
              weight: body.weight ?? 1,
              source: body.source ?? 'console',
              created_at: '2026-01-01T12:01:00Z'
            },
            201
          );
        }
      }),
      ['read', 'usage']
    );

    const { target, value: component } = mountState(
      ({ target }) => mount(RequestDetailActions, { target, props: { data: sampleDetail }, context: getAllContexts() }),
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    expect(labelContentNameMismatches(target)).toEqual([]);

    clickButton(target, '+1');
    await eventually(() => {
      expect(received).toHaveLength(1);
      expect(target.textContent).toContain('Saved score +1');
      expect(findButton(target, '-1')?.hasAttribute('aria-busy')).toBe(false);
    });
    expect(received[0]).toEqual({ value: 1, weight: 1, source: 'console' });

    clickButton(target, '-1');
    await eventually(() => {
      expect(received).toHaveLength(2);
      expect(target.textContent).toContain('Saved score -1');
      expect(findButton(target, '-1')?.hasAttribute('aria-busy')).toBe(false);
    });
    expect(received[1]).toEqual({ value: -1, weight: 1, source: 'console' });

    clickButton(target, 'Score');
    const scoreInput = target.querySelector<HTMLInputElement>('input[name="feedback_value"]');
    const weightInput = target.querySelector<HTMLInputElement>('input[name="feedback_weight"]');
    expect(scoreInput).not.toBeNull();
    expect(weightInput).not.toBeNull();
    scoreInput!.value = '4.5';
    scoreInput!.dispatchEvent(new Event('input', { bubbles: true }));
    weightInput!.value = '0.5';
    weightInput!.dispatchEvent(new Event('input', { bubbles: true }));

    clickButton(target, 'Save score');
    await eventually(() => {
      expect(received).toHaveLength(3);
      expect(target.textContent).toContain('Saved score +4.5');
    });
    expect(received[2]).toEqual({ value: 4.5, weight: 0.5, source: 'console' });
  });

  it('includes replay_request_id in Open in Playground link when local payload is available and permitted', async () => {
    serve(routes({ 'GET /api/v1/routes': () => json({ items: [] }) }), [
      'read',
      'usage',
      'playground',
      'read_payloads'
    ]);

    const retainedDetail: RequestDetail = {
      ...sampleDetail,
      payload_captured: true,
      local_payload_available: true,
      local_payload_expires_at: '2026-01-02T12:00:00Z'
    };

    const { target, value: component } = mountState(
      ({ target }) =>
        mount(RequestDetailActions, { target, props: { data: retainedDetail }, context: getAllContexts() }),
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    const link = target.querySelector<HTMLAnchorElement>('a[href*="/playground"]');
    expect(link?.getAttribute('href')).toBe(
      `/playground?route=support-chat&surface=openai&operation=generation&replay_request_id=${sampleDetail.id}`
    );
  });

  it('links Score and Weight validation errors to their inputs and keeps non-field server errors in an alert', async () => {
    serve(
      routes({
        'GET /api/v1/routes': () => json({ items: [] }),
        'POST /api/v1/requests/123e4567-e89b-12d3-a456-426614174000/feedback': () =>
          problem(500, 'Feedback service unavailable')
      }),
      ['read', 'usage']
    );

    const { target, value: component } = mountState(
      ({ target }) => mount(RequestDetailActions, { target, props: { data: sampleDetail }, context: getAllContexts() }),
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    clickButton(target, 'Score');
    const scoreInput = target.querySelector<HTMLInputElement>('input[name="feedback_value"]')!;
    const weightInput = target.querySelector<HTMLInputElement>('input[name="feedback_weight"]')!;

    setFieldValue(scoreInput, '25');
    setFieldValue(weightInput, '2');
    clickButton(target, 'Save score');

    await eventually(() => {
      assertInvalidFieldLinkage(scoreInput, 'Score must be a number from -10 to 10.');
      assertInvalidFieldLinkage(weightInput, 'Weight must be a number from 0 to 1.');
    });

    // Editing clears individual field error
    setFieldValue(scoreInput, '5');
    expect(scoreInput.getAttribute('aria-invalid')).toBeNull();
    setFieldValue(weightInput, '0.5');
    expect(weightInput.getAttribute('aria-invalid')).toBeNull();

    // Non-field server error renders in live alert summary
    clickButton(target, 'Save score');
    await eventually(() => {
      expect(target.querySelector('[data-error-summary][role="alert"]')?.textContent).toContain(
        'Feedback service unavailable'
      );
    });
  });
});
