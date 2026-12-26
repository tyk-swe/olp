import { describe, expect, it } from 'vitest';
import {
  buildWaterfallTree,
  formatDurationMs,
  nanosDurationMs,
  runSpansToWaterfallItems,
  traceToWaterfallItems,
  type TraceResponse,
  type WaterfallNodeInput
} from './waterfallTree.js';

function makeNode(overrides: Partial<WaterfallNodeInput> & { id: string; nodeKey: string }): WaterfallNodeInput {
  return {
    kind: 'span',
    label: overrides.id,
    startMs: 1000,
    endMs: 1200,
    durationMs: 200,
    status: 'ok',
    statusText: 'OK',
    ...overrides
  };
}

describe('buildWaterfallTree', () => {
  it('builds nested parent-child hierarchy ordered chronologically', () => {
    const tree = buildWaterfallTree([
      makeNode({
        id: 'child-late',
        nodeKey: 'span:c2',
        parentKey: 'span:root',
        startMs: 1300,
        endMs: 1500,
        durationMs: 200
      }),
      makeNode({ id: 'root', nodeKey: 'span:root', startMs: 1000, endMs: 1600, durationMs: 600 }),
      makeNode({
        id: 'child-early',
        nodeKey: 'span:c1',
        parentKey: 'span:root',
        startMs: 1050,
        endMs: 1250,
        durationMs: 200
      }),
      makeNode({
        id: 'grandchild',
        nodeKey: 'span:gc1',
        parentKey: 'span:c1',
        startMs: 1100,
        endMs: 1200,
        durationMs: 100
      })
    ]);

    expect(tree.totalDurationMs).toBe(600);
    expect(tree.roots).toHaveLength(1);
    expect(tree.flatNodes.map((n) => [n.id, n.depth])).toEqual([
      ['root', 0],
      ['child-early', 1],
      ['grandchild', 2],
      ['child-late', 1]
    ]);
    expect(tree.flatNodes[1].offsetMs).toBe(50);
    expect(tree.flatNodes[3].offsetPct).toBeCloseTo(50, 5);
  });

  it('preserves spans sharing a span ID and leaves ambiguous parents unresolved', () => {
    const tree = buildWaterfallTree([
      makeNode({ id: 'first', nodeKey: 'span:root' }),
      makeNode({ id: 'second', nodeKey: 'span:root' }),
      makeNode({ id: 'child', nodeKey: 'span:child', parentKey: 'span:root', startMs: 1100 })
    ]);

    expect(tree.roots.map((node) => node.id)).toEqual(['first', 'second', 'child']);
    expect(tree.roots[2].isOrphan).toBe(true);
  });

  it('attaches orphaned spans under the trace root without failing', () => {
    const tree = buildWaterfallTree([
      makeNode({ id: 'root', nodeKey: 'span:root', startMs: 1000, endMs: 1400, durationMs: 400 }),
      makeNode({
        id: 'orphan',
        nodeKey: 'span:orphan',
        parentKey: 'span:missing-parent',
        startMs: 1100,
        endMs: 1300,
        durationMs: 200
      })
    ]);

    expect(tree.roots).toHaveLength(2);
    const orphan = tree.flatNodes.find((n) => n.id === 'orphan');
    expect(orphan?.depth).toBe(0);
    expect(orphan?.isOrphan).toBe(true);
  });

  it('handles parent-child cycles gracefully by attaching to root', () => {
    const tree = buildWaterfallTree([
      makeNode({ id: 'a', nodeKey: 'span:a', parentKey: 'span:b', startMs: 1000, endMs: 1200, durationMs: 200 }),
      makeNode({ id: 'b', nodeKey: 'span:b', parentKey: 'span:a', startMs: 1050, endMs: 1150, durationMs: 100 })
    ]);

    expect(tree.flatNodes).toHaveLength(2);
    expect(tree.roots.length).toBeGreaterThanOrEqual(1);
  });

  it('clamps minor clock skew and negative durations to zero', () => {
    const tree = buildWaterfallTree([
      makeNode({ id: 'skewed', nodeKey: 'span:s1', startMs: 1000, endMs: 900, durationMs: -50 }),
      makeNode({ id: 'normal', nodeKey: 'span:s2', startMs: 1000, endMs: 1200, durationMs: 200 })
    ]);

    const skewed = tree.flatNodes.find((n) => n.id === 'skewed');
    expect(skewed?.durationMs).toBe(0);
    expect(skewed?.offsetMs).toBe(0);
    expect(skewed?.offsetPct).toBe(0);
    expect(skewed?.widthPct).toBeGreaterThan(0);
  });

  it('computes nanosecond durations accurately using BigInt', () => {
    expect(nanosDurationMs('1700000000100000000', '1700000000350500000')).toBeCloseTo(250.5, 4);
    expect(nanosDurationMs('1700000000500000000', '1700000000100000000')).toBe(0);
  });

  it('converts run spans and unified trace payloads into waterfall nodes', () => {
    const runItems = runSpansToWaterfallItems([
      {
        id: 'sp-1',
        trace_id: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
        span_id: '1111111111111111',
        parent_span_id: null,
        attempt_id: null,
        started_nanos: '1700000000000000000',
        ended_nanos: '1700000000500000000',
        category: 'invoke_agent',
        status: 1,
        received_at: '2026-01-01T00:00:01Z'
      },
      {
        id: 'sp-2',
        trace_id: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
        span_id: '2222222222222222',
        parent_span_id: '1111111111111111',
        attempt_id: 'att-1',
        started_nanos: '1700000000100000000',
        ended_nanos: '1700000000300000000',
        category: 'execute_tool',
        status: 2,
        received_at: '2026-01-01T00:00:01Z'
      }
    ]);

    const runTree = buildWaterfallTree(runItems);
    expect(runTree.flatNodes).toHaveLength(2);
    expect(runTree.flatNodes[1].depth).toBe(1);
    expect(runTree.flatNodes[1].status).toBe('error');

    const tracePayload: TraceResponse = {
      trace_id: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
      requests: [
        {
          id: 'req-1',
          trace_id: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
          runtime_generation_id: 'gen-1',
          api_key_id: 'key-1',
          origin: 'caller',
          parent_request_id: null,
          route: 'support-chat',
          operation: 'generation',
          surface: 'openai-chat',
          started_at: '2026-01-01T00:00:00.000Z',
          completed_at: '2026-01-01T00:00:00.400Z',
          status_code: 200,
          error_class: null,
          total_latency_ms: 400,
          first_byte_ms: 100,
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
          feedback_count: 0
        }
      ],
      spans: [],
      totals: {
        request_count: 1,
        span_count: 0,
        error_count: 0,
        total_duration_ms: 400,
        input_tokens: 120,
        output_tokens: 45,
        cached_input_tokens: 0,
        estimated_cost: '0.0012',
        charge: '0.0015',
        currency: 'USD',
        unpriced: false
      },
      requests_truncated: false,
      spans_truncated: false,
      request_limit: 200,
      span_limit: 500
    };
    const traceTree = buildWaterfallTree(traceToWaterfallItems(tracePayload));
    expect(traceTree.flatNodes).toHaveLength(1);
    expect(traceTree.flatNodes[0].label).toBe('support-chat');
    expect(traceTree.flatNodes[0].durationMs).toBe(400);
  });

  it('formats durations across milliseconds, seconds, and minutes', () => {
    expect(formatDurationMs(0.4)).toBe('<1 ms');
    expect(formatDurationMs(245)).toBe('245 ms');
    expect(formatDurationMs(1850)).toBe('1.85 s');
    expect(formatDurationMs(65_000)).toBe('1m 5.0s');
    expect(formatDurationMs(null)).toBe('—');
  });
});
