import type { components, paths } from '#lib/management/schema.js';
import { stateTitle } from '#lib/format.js';

export type TraceResponse = components['schemas']['TraceResponse'];
export type TraceSpanItem = components['schemas']['TraceSpanItem'];
export type RunSpanView =
  paths['/api/v1/agent-runs/{run_id}/spans']['get']['responses']['200']['content']['application/json']['items'][number];

export type WaterfallStatus = 'ok' | 'error' | 'warning' | 'unset';

export interface WaterfallNodeInput {
  id: string;
  nodeKey: string;
  parentKey?: string | null;
  kind: 'request' | 'span';
  label: string;
  sublabel?: string | null;
  startMs: number;
  endMs: number;
  durationMs: number;
  status: WaterfallStatus;
  statusText: string;
  inputTokens?: number | null;
  outputTokens?: number | null;
  cost?: string | null;
  currency?: string | null;
  href?: string | null;
  meta?: Record<string, unknown>;
}

export interface WaterfallNode extends WaterfallNodeInput {
  depth: number;
  isOrphan: boolean;
  hasChildren: boolean;
  childCount: number;
  offsetMs: number;
  offsetPct: number;
  widthPct: number;
  children: WaterfallNode[];
}

export interface WaterfallTree {
  roots: WaterfallNode[];
  flatNodes: WaterfallNode[];
  traceStartMs: number;
  traceEndMs: number;
  totalDurationMs: number;
}

const MIN_BAR_WIDTH_PCT = 0.75;

/**
 * Safely converts an unsigned integer nanosecond string to epoch milliseconds
 * without precision issues on relative deltas when paired with a reference anchor.
 */
export function nanosToEpochMs(nanos: string): number {
  try {
    const value = BigInt(nanos.trim());
    if (value <= 0n) return 0;
    const ms = value / 1_000_000n;
    const rem = value % 1_000_000n;
    return Number(ms) + Number(rem) / 1_000_000;
  } catch {
    return 0;
  }
}

export function nanosDurationMs(startedNanos: string, endedNanos: string): number {
  try {
    const start = BigInt(startedNanos.trim());
    const end = BigInt(endedNanos.trim());
    const diff = end - start;
    if (diff <= 0n) return 0;
    const ms = diff / 1_000_000n;
    const rem = diff % 1_000_000n;
    return Number(ms) + Number(rem) / 1_000_000;
  } catch {
    return 0;
  }
}

export function formatDurationMs(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms)) return '—';
  const clamped = Math.max(0, ms);
  if (clamped < 1) return '<1 ms';
  if (clamped < 1000) return `${Math.round(clamped)} ms`;
  if (clamped < 60_000) return `${(clamped / 1000).toFixed(2)} s`;
  const minutes = Math.floor(clamped / 60_000);
  const seconds = ((clamped % 60_000) / 1000).toFixed(1);
  return `${minutes}m ${seconds}s`;
}

/**
 * Reconstructs a chronological parent-child waterfall tree from normalized spans
 * and/or gateway requests. Orphaned parent references and cycles are attached
 * gracefully under the trace root, and minor clock skew is clamped to zero.
 */
export function buildWaterfallTree(items: WaterfallNodeInput[]): WaterfallTree {
  if (items.length === 0) {
    return { roots: [], flatNodes: [], traceStartMs: 0, traceEndMs: 0, totalDurationMs: 0 };
  }

  let traceStartMs = Number.POSITIVE_INFINITY;
  let traceEndMs = Number.NEGATIVE_INFINITY;
  for (const item of items) {
    const start = Number.isFinite(item.startMs) ? item.startMs : 0;
    const duration = Math.max(0, Number.isFinite(item.durationMs) ? item.durationMs : 0);
    const end = Math.max(start, Number.isFinite(item.endMs) ? item.endMs : start + duration);
    if (start < traceStartMs) traceStartMs = start;
    if (end > traceEndMs) traceEndMs = end;
  }
  if (!Number.isFinite(traceStartMs)) traceStartMs = 0;
  if (!Number.isFinite(traceEndMs) || traceEndMs < traceStartMs) traceEndMs = traceStartMs;
  const totalDurationMs = Math.max(0, traceEndMs - traceStartMs);

  const byKey = new Map<string, WaterfallNode | null>();
  const nodes: WaterfallNode[] = [];
  const orderedInputs = [...items].sort((a, b) =>
    a.startMs !== b.startMs ? a.startMs - b.startMs : a.id.localeCompare(b.id)
  );

  for (const input of orderedInputs) {
    const durationMs = Math.max(0, Number.isFinite(input.durationMs) ? input.durationMs : 0);
    const offsetMs = Math.max(0, (Number.isFinite(input.startMs) ? input.startMs : traceStartMs) - traceStartMs);
    const rawOffsetPct = totalDurationMs > 0 ? (offsetMs / totalDurationMs) * 100 : 0;
    const offsetPct = Math.min(100, Math.max(0, rawOffsetPct));
    const rawWidthPct = totalDurationMs > 0 ? (durationMs / totalDurationMs) * 100 : 100;
    const maxAllowedWidth = Math.max(MIN_BAR_WIDTH_PCT, 100 - offsetPct);
    const widthPct = Math.min(maxAllowedWidth, Math.max(MIN_BAR_WIDTH_PCT, rawWidthPct));

    const node: WaterfallNode = {
      ...input,
      durationMs,
      depth: 0,
      isOrphan: false,
      hasChildren: false,
      childCount: 0,
      offsetMs,
      offsetPct,
      widthPct,
      children: []
    };
    nodes.push(node);
    // Different principals can report the same span ID. Keep both rows and avoid guessing a parent.
    byKey.set(node.nodeKey, byKey.has(node.nodeKey) ? null : node);
  }

  // Detect ancestor cycles before attaching so cyclic spans attach to root cleanly.
  function createsCycle(nodeKey: string, candidateParentKey: string): boolean {
    let cursor: string | null | undefined = candidateParentKey;
    const seen = new Set<string>([nodeKey]);
    while (cursor) {
      if (seen.has(cursor)) return true;
      seen.add(cursor);
      cursor = byKey.get(cursor)?.parentKey;
    }
    return false;
  }

  const roots: WaterfallNode[] = [];
  for (const node of nodes) {
    const parentKey = node.parentKey?.trim() || null;
    if (!parentKey) {
      roots.push(node);
      continue;
    }
    const parent = byKey.get(parentKey);
    if (!parent || createsCycle(node.nodeKey, parentKey)) {
      node.isOrphan = true;
      roots.push(node);
      continue;
    }
    parent.children.push(node);
  }

  const flatNodes: WaterfallNode[] = [];
  function visit(list: WaterfallNode[], depth: number) {
    list.sort((a, b) => (a.startMs !== b.startMs ? a.startMs - b.startMs : a.id.localeCompare(b.id)));
    for (const node of list) {
      node.depth = depth;
      node.hasChildren = node.children.length > 0;
      node.childCount = node.children.length;
      flatNodes.push(node);
      if (node.children.length > 0) {
        visit(node.children, depth + 1);
      }
    }
  }
  visit(roots, 0);

  return { roots, flatNodes, traceStartMs, traceEndMs, totalDurationMs };
}

const SPAN_STATUS_LABELS = ['Unset', 'OK', 'Error'] as const;

function spanStatusToWaterfall(status: number): { status: WaterfallStatus; statusText: string } {
  if (status === 2) return { status: 'error', statusText: 'Error' };
  if (status === 1) return { status: 'ok', statusText: 'OK' };
  return { status: 'unset', statusText: SPAN_STATUS_LABELS[status] ?? 'Unset' };
}

function requestStatusToWaterfall(
  statusCode?: number | null,
  errorClass?: string | null
): { status: WaterfallStatus; statusText: string } {
  if (errorClass) return { status: 'error', statusText: errorClass };
  if (statusCode == null) return { status: 'unset', statusText: 'In progress' };
  if (statusCode >= 500) return { status: 'error', statusText: `HTTP ${statusCode}` };
  if (statusCode >= 400) return { status: 'warning', statusText: `HTTP ${statusCode}` };
  return { status: 'ok', statusText: `HTTP ${statusCode}` };
}

/**
 * Converts Agent Run linked OTLP spans into normalized waterfall inputs.
 */
export function runSpansToWaterfallItems(spans: RunSpanView[]): WaterfallNodeInput[] {
  return spans.map((span) => {
    const startMs = nanosToEpochMs(span.started_nanos);
    const durationMs = nanosDurationMs(span.started_nanos, span.ended_nanos);
    const endMs = startMs + durationMs;
    const { status, statusText } = spanStatusToWaterfall(span.status);
    return {
      id: span.id,
      nodeKey: `span:${span.trace_id}:${span.span_id}`,
      parentKey: span.parent_span_id ? `span:${span.trace_id}:${span.parent_span_id}` : null,
      kind: 'span',
      label: stateTitle(span.category),
      sublabel: span.span_id,
      startMs,
      endMs,
      durationMs,
      status,
      statusText,
      meta: { span }
    };
  });
}

/**
 * Converts a unified TraceResponse (correlated gateway requests + ingested OTLP spans)
 * into normalized waterfall inputs.
 */
export function traceToWaterfallItems(trace: TraceResponse): WaterfallNodeInput[] {
  const items: WaterfallNodeInput[] = [];

  for (const span of trace.spans) {
    const startMs = nanosToEpochMs(span.started_nanos);
    const durationMs = nanosDurationMs(span.started_nanos, span.ended_nanos);
    const endMs = startMs + durationMs;
    const { status, statusText } = spanStatusToWaterfall(span.status);
    items.push({
      id: `span-${span.id}`,
      nodeKey: `span:${span.trace_id}:${span.span_id}`,
      parentKey: span.parent_span_id ? `span:${span.trace_id}:${span.parent_span_id}` : null,
      kind: 'span',
      label: stateTitle(span.category),
      sublabel: span.span_id,
      startMs,
      endMs,
      durationMs,
      status,
      statusText,
      inputTokens: span.input_tokens ?? null,
      outputTokens: span.output_tokens ?? null,
      meta: { type: 'span', span }
    });
  }

  for (const req of trace.requests) {
    const startMs = Date.parse(req.started_at) || 0;
    const completedMs = req.completed_at ? Date.parse(req.completed_at) : Number.NaN;
    const durationMs =
      req.total_latency_ms != null
        ? Math.max(0, req.total_latency_ms)
        : Number.isFinite(completedMs)
          ? Math.max(0, completedMs - startMs)
          : 0;
    const endMs = startMs + durationMs;
    const { status, statusText } = requestStatusToWaterfall(req.status_code, req.error_class);
    items.push({
      id: `req-${req.id}`,
      nodeKey: `req:${req.id}`,
      parentKey: req.parent_request_id ? `req:${req.parent_request_id}` : null,
      kind: 'request',
      label: req.route,
      sublabel: `${stateTitle(req.operation)} · ${req.surface}`,
      startMs,
      endMs,
      durationMs,
      status,
      statusText,
      inputTokens: req.input_tokens ?? null,
      outputTokens: req.output_tokens ?? null,
      cost: req.estimated_cost ?? null,
      currency: req.currency ?? null,
      meta: { type: 'request', request: req }
    });
  }

  return items;
}
