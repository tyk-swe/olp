import { flushSync, getAllContexts, mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { labelContentNameMismatches } from '#test/a11y.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountState, mountWithState, setFieldValue } from '#test/mount.js';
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

  it('does not carry a score and weight draft over to another request', () => {
    serve(routes({ 'GET /api/v1/routes': () => json({ items: [] }) }), ['read', 'usage']);
    const props = $state({ data: sampleDetail });
    const { target } = mountWithState(RequestDetailActions, props, { attach: true });
    const field = (name: string) => target.querySelector<HTMLInputElement>(`input[name="${name}"]`)!;

    clickButton(target, 'Score');
    setFieldValue(field('feedback_value'), '8');
    setFieldValue(field('feedback_weight'), '0.5');

    props.data = { ...sampleDetail, id: '223e4567-e89b-12d3-a456-426614174000' };
    flushSync();
    clickButton(target, 'Score');

    expect(field('feedback_value').value).toBe('1');
    expect(field('feedback_weight').value).toBe('1');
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

  it('saves a request with a local captured payload to a dataset with provenance metadata', async () => {
    const createdItems: Array<Record<string, unknown>> = [];
    serve(
      routes({
        'GET /api/v1/routes': () => json({ items: [{ id: 'r1', slug: 'support-chat', project_id: 'proj-1' }] }),
        'GET /api/v1/requests/123e4567-e89b-12d3-a456-426614174000/payload': () =>
          json({
            request_id: sampleDetail.id,
            policy_id: null,
            input: { messages: [{ role: 'user', content: 'Where is my refund?' }] },
            output: 'Your refund is on the way.',
            tool_calls: null,
            byte_size: 120,
            captured_at: '2026-01-01T12:00:01Z',
            expires_at: '2026-01-02T12:00:01Z'
          }),
        'GET /api/v1/evals/datasets': () =>
          json({ items: [{ id: 'ds-1', name: 'Support Regressions', item_count: 2 }] }),
        'POST /api/v1/evals/datasets/ds-1/items': async (request: Request) => {
          createdItems.push((await request.json()) as Record<string, unknown>);
          return json({ id: 'item-1' }, 201);
        }
      }),
      ['read', 'usage', 'configure', 'read_payloads']
    );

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

    clickButton(target, 'Save to dataset');

    await eventually(() => {
      const dialog = target.querySelector('[data-testid="save-to-dataset-dialog"]');
      expect(dialog).not.toBeNull();
      const textareas = dialog!.querySelectorAll<HTMLTextAreaElement>('textarea');
      expect(textareas[0]?.value).toBe('Where is my refund?');
      expect(textareas[1]?.value).toBe('Your refund is on the way.');
    });

    clickButton(target.querySelector('[data-testid="save-to-dataset-dialog"]')!, 'Save test case');

    await eventually(() => expect(createdItems).toHaveLength(1));
    expect(createdItems[0]).toEqual({
      input: 'Where is my refund?',
      variables: {},
      expected_output: 'Your refund is on the way.',
      metadata: {
        source: 'request_log',
        request_id: sampleDetail.id,
        trace_id: sampleDetail.trace_id,
        route: 'support-chat'
      }
    });
  });

  it('hides Save to dataset when local_payload_available is false or caller lacks configure permission', () => {
    serve(routes({ 'GET /api/v1/routes': () => json({ items: [] }) }), ['read', 'usage', 'read_payloads']);

    const { target, value: component } = mountState(
      ({ target }) =>
        mount(RequestDetailActions, {
          target,
          props: { data: { ...sampleDetail, local_payload_available: true } },
          context: getAllContexts()
        }),
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    expect(findButton(target, 'Save to dataset')).toBeUndefined();
  });

  it('submits optional comment and key-value tags in metadata from the weighted feedback form', async () => {
    const received: Array<{ value: number; weight?: number; source?: string; metadata?: Record<string, unknown> }> = [];
    serve(
      routes({
        'GET /api/v1/routes': () => json({ items: [] }),
        'POST /api/v1/requests/123e4567-e89b-12d3-a456-426614174000/feedback': async (request: Request) => {
          const body = (await request.json()) as {
            value: number;
            weight?: number;
            source?: string;
            metadata?: Record<string, unknown>;
          };
          received.push(body);
          return json(
            {
              id: 'fb-2',
              request_id: sampleDetail.id,
              value: body.value,
              weight: body.weight ?? 1,
              source: body.source ?? 'console',
              metadata: body.metadata ?? {},
              created_at: '2026-01-01T12:02:00Z'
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

    clickButton(target, 'Score');
    const scoreInput = target.querySelector<HTMLInputElement>('input[name="feedback_value"]');
    const weightInput = target.querySelector<HTMLInputElement>('input[name="feedback_weight"]');
    const commentInput = target.querySelector<HTMLTextAreaElement>('textarea[name="feedback_comment"]');
    expect(scoreInput).not.toBeNull();
    expect(weightInput).not.toBeNull();
    expect(commentInput).not.toBeNull();

    scoreInput!.value = '-2';
    scoreInput!.dispatchEvent(new Event('input', { bubbles: true }));
    weightInput!.value = '0.75';
    weightInput!.dispatchEvent(new Event('input', { bubbles: true }));
    commentInput!.value = 'Cited an outdated refund policy';
    commentInput!.dispatchEvent(new Event('input', { bubbles: true }));

    clickButton(target, 'Add field');
    const keyInput = target.querySelector<HTMLInputElement>('input[placeholder="category"]');
    const valInput = target.querySelector<HTMLInputElement>('input[placeholder="hallucination"]');
    expect(keyInput).not.toBeNull();
    expect(valInput).not.toBeNull();
    keyInput!.value = 'category';
    keyInput!.dispatchEvent(new Event('input', { bubbles: true }));
    valInput!.value = 'policy_error';
    valInput!.dispatchEvent(new Event('input', { bubbles: true }));

    clickButton(target, 'Save score');
    await eventually(() => {
      expect(received).toHaveLength(1);
      expect(target.textContent).toContain('Saved score -2');
    });
    expect(received[0]).toEqual({
      value: -2,
      weight: 0.75,
      source: 'console',
      metadata: { category: 'policy_error', text: 'Cited an outdated refund policy' }
    });
  });
});
