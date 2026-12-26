import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { mountWithState, reportedError } from '#test/mount.js';
import PlaygroundCompareView from './PlaygroundCompareView.svelte';
import compareViewSource from './PlaygroundCompareView.svelte?raw';
import type { PlaygroundState } from './playgroundState.svelte';

function makeLane(id: string, model: string, overrides: Record<string, unknown> = {}) {
  const execution = $state({
    streaming: false,
    streamText: '',
    streamAssistantText: '',
    streamDone: null as Record<string, unknown> | null,
    streamProblem: null as string | null,
    lastResponse: null as Record<string, unknown> | null,
    lastError: null as string | null,
    mutation: {
      isPending: false,
      isError: false,
      error: null as unknown,
      data: undefined as Record<string, unknown> | undefined
    }
  });

  const lane = $state({
    id,
    model,
    messages: [] as Array<{ role: 'user' | 'assistant'; content: string }>,
    showRawFrames: false,
    laneError: null as string | null,
    execution,
    providerModel: null as string | null,
    ttftMs: null as number | null,
    latencyMs: null as number | null,
    usage: null as { total_tokens: number } | null,
    estimatedCost: null as string | null,
    currency: 'USD' as string | null,
    cancel: vi.fn(),
    get running(): boolean {
      return this.execution.streaming || this.execution.mutation.isPending;
    },
    get error(): string | null {
      return this.laneError ?? this.execution.streamProblem ?? this.execution.lastError;
    },
    get hasMetrics(): boolean {
      return Boolean(this.execution.streamDone || this.execution.lastResponse || this.execution.mutation.data);
    },
    ...overrides
  });

  return lane;
}

function makePlayground(lanes = [makeLane('lane-1', 'route-a'), makeLane('lane-2', 'route-b')]) {
  const compare = $state({
    lanes,
    followUpInput: '',
    settingsCollapsed: false,
    validationError: '',
    streamEnabled: true,
    bestTtft: null as number | null,
    bestLatency: null as number | null,
    bestCost: null as number | null,
    get running(): boolean {
      return this.lanes.some((lane) => lane.running);
    },
    get canAddLane(): boolean {
      return this.lanes.length < 3;
    },
    addLane: vi.fn(),
    removeLane: vi.fn(),
    cancelAll: vi.fn(),
    submit: vi.fn((event?: SubmitEvent) => event?.preventDefault())
  });

  const playground = $state({
    compare,
    routes: {
      data: [
        { id: '1', slug: 'route-a' },
        { id: '2', slug: 'route-b' }
      ]
    },
    systemPrompt: '',
    temperature: '',
    topP: '',
    maxOutputTokens: ''
  });

  return playground;
}

describe('PlaygroundCompareView accessibility', () => {
  it('makes each lane thread keyboard-focusable without aria-live and renders raw frames via CodeBlock', () => {
    const lane1 = makeLane('lane-1', 'route-a');
    lane1.showRawFrames = true;
    lane1.execution.streamText = 'data: {"delta":"hi"}\n\n';
    const lane2 = makeLane('lane-2', 'route-b');
    const playground = makePlayground([lane1, lane2]);

    const { target } = mountWithState(PlaygroundCompareView, { playground: playground as unknown as PlaygroundState });

    const threads = [...target.querySelectorAll<HTMLElement>('.lane-thread')];
    expect(threads).toHaveLength(2);

    const labels = threads.map((thread) => thread.getAttribute('aria-label'));
    expect(labels).toEqual(['Lane 1 conversation thread', 'Lane 2 conversation thread']);
    for (const thread of threads) {
      expect(thread.getAttribute('role')).toBe('region');
      expect(thread.getAttribute('tabindex')).toBe('0');
      expect(thread.getAttribute('aria-live')).toBeNull();
    }

    const rawFrames = target.querySelector<HTMLElement>('[data-testid="compare-lane-0-raw-frames"]');
    expect(rawFrames).not.toBeNull();
    expect(rawFrames?.tagName).toBe('PRE');
    expect(rawFrames?.classList.contains('code-block')).toBe(true);
    expect(rawFrames?.getAttribute('role')).toBe('region');
    expect(rawFrames?.getAttribute('aria-label')).toBe('Lane 1 raw frames');
    expect(rawFrames?.getAttribute('tabindex')).toBe('0');
    expect(rawFrames?.style.maxHeight).toBe('14rem');
    expect(rawFrames?.textContent).toBe('data: {"delta":"hi"}\n\n');
  });

  it('announces compare lifecycle transitions in a single status region without token flooding or skeleton duplication', () => {
    const lane1 = makeLane('lane-1', 'route-a');
    const lane2 = makeLane('lane-2', 'route-b');
    const playground = makePlayground([lane1, lane2]);

    const { target } = mountWithState(PlaygroundCompareView, { playground: playground as unknown as PlaygroundState });

    const section = target.querySelector('section.compare-main')!;
    expect(section).not.toBeNull();
    const statusNode = section.querySelector(':scope > p.sr-only[role="status"]')!;
    expect(statusNode).not.toBeNull();
    expect(statusNode.getAttribute('aria-atomic')).toBe('true');
    expect(statusNode.textContent).toBe('');

    // Start streaming on both lanes: skeletons are hidden from AT and lifecycle announces start once.
    lane1.execution.streaming = true;
    lane2.execution.streaming = true;
    flushSync();

    expect(statusNode.textContent).toBe('Comparing routes…');
    const visibleStatusNodes = [...section.querySelectorAll('[role="status"]')].filter(
      (node) => !node.closest('[aria-hidden="true"]')
    );
    expect(visibleStatusNodes).toEqual([statusNode]);

    // Streaming token updates do not mutate the live region and stay outside live regions.
    lane1.execution.streamAssistantText = 'Hello';
    lane2.execution.streamAssistantText = 'Hi';
    flushSync();
    expect(statusNode.textContent).toBe('Comparing routes…');
    for (const node of section.querySelectorAll('.assistant-text.streaming')) {
      expect(node.closest('[aria-live], [role="status"], [role="alert"]')).toBeNull();
    }

    lane1.execution.streamAssistantText = 'Hello world';
    flushSync();
    expect(statusNode.textContent).toBe('Comparing routes…');

    // First lane finishes: announces partial completion count.
    lane1.execution.streaming = false;
    lane1.execution.streamDone = { id: 'resp-1', latency_ms: 40 };
    flushSync();
    expect(statusNode.textContent).toBe('1 of 2 routes complete.');

    // Second lane finishes: announces all lanes complete.
    lane2.execution.streaming = false;
    lane2.execution.streamDone = { id: 'resp-2', latency_ms: 55 };
    flushSync();
    expect(statusNode.textContent).toBe('Comparison complete. All 2 routes finished.');

    // Lane errors render Callout with role="alert".
    lane1.execution.streamDone = null;
    lane2.execution.streamDone = null;
    lane1.execution.streamProblem = 'Upstream timeout';
    flushSync();
    expect(statusNode.textContent).toBe('');
    const alertCallout = section.querySelector('.callout.danger[role="alert"]');
    expect(alertCallout?.textContent).toContain('Upstream timeout');
  });

  it('binds validation errors directly onto the follow-up input instead of the form', () => {
    const playground = makePlayground();
    const { target } = mountWithState(
      PlaygroundCompareView,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    const form = target.querySelector<HTMLFormElement>('form.followup-bar')!;
    const input = target.querySelector<HTMLTextAreaElement>('textarea.followup-input')!;
    expect(form.getAttribute('aria-describedby')).toBeNull();
    expect(input.getAttribute('aria-invalid')).toBeNull();
    expect(input.getAttribute('aria-describedby')).toBeNull();
    expect(reportedError(input)).toBeUndefined();

    playground.compare.validationError = 'Enter a message to send to the comparison routes.';
    flushSync();

    expect(form.getAttribute('aria-describedby')).toBeNull();
    expect(input.getAttribute('aria-invalid')).toBe('true');
    const errorEl = target.querySelector<HTMLElement>('.field-error[role="alert"]');
    expect(errorEl).not.toBeNull();
    expect(input.getAttribute('aria-describedby')).toBe(errorEl?.id);
    expect(reportedError(input)).toBe('Enter a message to send to the comparison routes.');

    playground.compare.validationError = '';
    flushSync();
    expect(input.getAttribute('aria-invalid')).toBeNull();
    expect(input.getAttribute('aria-describedby')).toBeNull();
  });

  it('preserves a visible focus ring on followup-input without suppressing outline', () => {
    expect(compareViewSource).not.toMatch(/\.followup-input:focus\)?\s*\{[^}]*outline\s*:\s*none/i);
    expect(compareViewSource).toMatch(
      /\.followup-input:focus-visible\)?\s*\{[^}]*outline\s*:\s*2px solid var\(--focus\)/
    );
  });
});

type LaneOverride = {
  id: string;
  model: string;
  ttftMs: number | null;
  latencyMs: number | null;
  estimatedCost: string | null;
  currency?: string | null;
  hasMetrics?: boolean;
  totalTokens?: number | null;
};

function makeMetricLane(override: LaneOverride) {
  return {
    id: override.id,
    model: override.model,
    providerModel: override.model ? `provider/${override.model}` : null,
    messages: [],
    showRawFrames: false,
    running: false,
    error: null,
    ttftMs: override.ttftMs,
    latencyMs: override.latencyMs,
    estimatedCost: override.estimatedCost,
    currency: override.currency ?? 'USD',
    hasMetrics: override.hasMetrics ?? override.estimatedCost !== null,
    usage: override.totalTokens != null ? { total_tokens: override.totalTokens } : null,
    execution: { streaming: false, streamText: '', streamAssistantText: '', mutation: { isPending: false } },
    cancel: vi.fn()
  };
}

function makeComparePlayground(lanes: ReturnType<typeof makeMetricLane>[]) {
  const ttfts = lanes.map((l) => l.ttftMs).filter((v): v is number => v !== null);
  const latencies = lanes.map((l) => l.latencyMs).filter((v): v is number => v !== null);
  const costs = lanes
    .map((l) => (l.estimatedCost !== null ? Number(l.estimatedCost) : Number.NaN))
    .filter((v) => Number.isFinite(v));

  const state = $state({
    routes: { data: [] },
    systemPrompt: '',
    temperature: '',
    topP: '',
    maxOutputTokens: '',
    compare: {
      lanes,
      settingsCollapsed: false,
      streamEnabled: true,
      running: false,
      canAddLane: lanes.length < 3,
      validationError: '',
      followUpInput: '',
      bestTtft: ttfts.length > 0 ? Math.min(...ttfts) : null,
      bestLatency: latencies.length > 0 ? Math.min(...latencies) : null,
      bestCost: costs.length > 0 ? Math.min(...costs) : null,
      addLane: vi.fn(),
      removeLane: vi.fn(),
      cancelAll: vi.fn(),
      submit: vi.fn()
    }
  });
  return state;
}

describe('PlaygroundCompareView best-metric accessibility cues', () => {
  it('renders visible Fastest and Cheapest cues only on winning metrics', () => {
    const playground = makeComparePlayground([
      makeMetricLane({
        id: 'lane-1',
        model: 'route-fast',
        ttftMs: 120,
        latencyMs: 900,
        estimatedCost: '0.0042',
        totalTokens: 250
      }),
      makeMetricLane({
        id: 'lane-2',
        model: 'route-cheap',
        ttftMs: 310,
        latencyMs: 650,
        estimatedCost: '0.0015',
        totalTokens: 240
      })
    ]);

    const { target } = mountWithState(PlaygroundCompareView, { playground: playground as unknown as PlaygroundState });

    const lane0Metrics = [...target.querySelectorAll('[data-testid="compare-lane-0"] .lane-footer .metric')];
    const lane1Metrics = [...target.querySelectorAll('[data-testid="compare-lane-1"] .lane-footer .metric')];

    expect(lane0Metrics).toHaveLength(4);
    expect(lane1Metrics).toHaveLength(4);

    // Lane 0 wins TTFT only
    expect(lane0Metrics[0]?.classList.contains('metric-best')).toBe(true);
    expect(lane0Metrics[0]?.querySelector('.metric-best-cue')?.textContent?.trim()).toBe('Fastest');
    expect(lane0Metrics[1]?.classList.contains('metric-best')).toBe(false);
    expect(lane0Metrics[1]?.querySelector('.metric-best-cue')).toBeNull();
    expect(lane0Metrics[2]?.querySelector('.metric-best-cue')).toBeNull();
    expect(lane0Metrics[3]?.classList.contains('metric-best')).toBe(false);
    expect(lane0Metrics[3]?.querySelector('.metric-best-cue')).toBeNull();

    // Lane 1 wins Latency and Cost
    expect(lane1Metrics[0]?.classList.contains('metric-best')).toBe(false);
    expect(lane1Metrics[0]?.querySelector('.metric-best-cue')).toBeNull();
    expect(lane1Metrics[1]?.classList.contains('metric-best')).toBe(true);
    expect(lane1Metrics[1]?.querySelector('.metric-best-cue')?.textContent?.trim()).toBe('Fastest');
    expect(lane1Metrics[2]?.querySelector('.metric-best-cue')).toBeNull();
    expect(lane1Metrics[3]?.classList.contains('metric-best')).toBe(true);
    expect(lane1Metrics[3]?.querySelector('.metric-best-cue')?.textContent?.trim()).toBe('Cheapest');
  });

  it('omits best-metric cues when no metrics have been recorded', () => {
    const playground = makeComparePlayground([
      makeMetricLane({ id: 'lane-1', model: 'route-a', ttftMs: null, latencyMs: null, estimatedCost: null }),
      makeMetricLane({ id: 'lane-2', model: 'route-b', ttftMs: null, latencyMs: null, estimatedCost: null })
    ]);

    const { target } = mountWithState(PlaygroundCompareView, { playground: playground as unknown as PlaygroundState });

    expect(target.querySelectorAll('.metric-best')).toHaveLength(0);
    expect(target.querySelectorAll('.metric-best-cue')).toHaveLength(0);
  });
});

function makeFocusLane(id: string, model: string, running = false) {
  const lane = $state({
    id,
    model,
    messages: [],
    showRawFrames: false,
    running,
    error: null as string | null,
    providerModel: null as string | null,
    ttftMs: null as number | null,
    latencyMs: null as number | null,
    usage: null,
    hasMetrics: false,
    estimatedCost: null as string | null,
    currency: null as string | null,
    execution: { streaming: false, streamText: '', streamAssistantText: '', mutation: { isPending: false } },
    cancel: vi.fn()
  });
  return lane;
}

function makeFocusPlayground(
  initialLanes = [makeFocusLane('l1', 'route-a'), makeFocusLane('l2', 'route-b'), makeFocusLane('l3', 'route-c')]
) {
  const lanes = $state(initialLanes);
  const compare = $state({
    lanes,
    settingsCollapsed: false,
    streamEnabled: false,
    running: false,
    canAddLane: false,
    bestTtft: null,
    bestLatency: null,
    bestCost: null,
    validationError: '',
    followUpInput: '',
    addLane: vi.fn(),
    removeLane(id: string) {
      const idx = compare.lanes.findIndex((lane) => lane.id === id);
      if (idx >= 0) compare.lanes.splice(idx, 1);
    },
    submit: vi.fn(),
    cancelAll: vi.fn()
  });
  const playground = $state({
    compare,
    routes: { data: [] },
    systemPrompt: '',
    temperature: '',
    topP: '',
    maxOutputTokens: ''
  });
  return playground;
}

describe('PlaygroundCompareView focus handoff', () => {
  it('swaps focus between collapse and expand shared settings buttons', async () => {
    const playground = makeFocusPlayground();
    const { target } = mountWithState(
      PlaygroundCompareView,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    const collapseBtn = target.querySelector<HTMLButtonElement>('button[aria-label="Collapse shared settings"]')!;
    collapseBtn.focus();
    collapseBtn.click();
    flushSync();
    await Promise.resolve();

    const expandBtn = target.querySelector<HTMLButtonElement>('button[aria-label="Expand shared settings"]')!;
    expect(document.activeElement).toBe(expandBtn);

    expandBtn.click();
    flushSync();
    await Promise.resolve();

    const restoredCollapse = target.querySelector<HTMLButtonElement>('button[aria-label="Collapse shared settings"]')!;
    expect(document.activeElement).toBe(restoredCollapse);
  });

  it('moves focus to the next remove button and falls back to the remaining lane route input or follow-up input', async () => {
    const playground = makeFocusPlayground();
    const { target } = mountWithState(
      PlaygroundCompareView,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    // 3 lanes -> remove lane 2 -> focuses remaining lane 2 (formerly lane 3) remove button
    const removeButtons = () => target.querySelectorAll<HTMLButtonElement>('[data-remove-lane]');
    expect(removeButtons()).toHaveLength(3);

    removeButtons()[1]!.focus();
    removeButtons()[1]!.click();
    flushSync();
    await Promise.resolve();

    expect(removeButtons()).toHaveLength(2);
    expect(document.activeElement).toBe(removeButtons()[1]);

    // 2 lanes -> remove lane 2 -> 1 lane left (no remove buttons) -> focuses remaining .lane-route-input
    removeButtons()[1]!.focus();
    removeButtons()[1]!.click();
    flushSync();
    await Promise.resolve();

    expect(removeButtons()).toHaveLength(0);
    const remainingInput = target.querySelector<HTMLInputElement>('.lane-route-input')!;
    expect(document.activeElement).toBe(remainingInput);
  });

  it('falls back to the follow-up input when the last remaining lane route input is disabled', async () => {
    const playground = makeFocusPlayground([
      makeFocusLane('l1', 'route-a', true),
      makeFocusLane('l2', 'route-b', false)
    ]);
    const { target } = mountWithState(
      PlaygroundCompareView,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    const removeBtn = target.querySelector<HTMLButtonElement>('[data-remove-lane]')!;
    removeBtn.focus();
    removeBtn.click();
    flushSync();
    await Promise.resolve();

    const followUpInput = target.querySelector<HTMLTextAreaElement>('.followup-input')!;
    expect(document.activeElement).toBe(followUpInput);
  });

  it('moves focus to the newly added third lane route control when Add route unmounts', async () => {
    const playground = makeFocusPlayground([makeFocusLane('l1', 'route-a'), makeFocusLane('l2', 'route-b')]);
    playground.compare.canAddLane = true;
    playground.compare.addLane = vi.fn((model = '') => {
      playground.compare.lanes = [
        ...playground.compare.lanes,
        makeFocusLane(`l${playground.compare.lanes.length + 1}`, model)
      ];
      playground.compare.canAddLane = playground.compare.lanes.length < 3;
    });
    const { target } = mountWithState(
      PlaygroundCompareView,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    const addRouteBtn = [...target.querySelectorAll<HTMLButtonElement>('button')].find((btn) =>
      btn.textContent?.includes('Add route')
    )!;
    addRouteBtn.focus();
    addRouteBtn.click();
    flushSync();
    await Promise.resolve();

    expect(target.querySelectorAll<HTMLInputElement>('.lane-route-input')).toHaveLength(3);
    const thirdLaneInput = target.querySelectorAll<HTMLInputElement>('.lane-route-input')[2];
    expect(document.activeElement).toBe(thirdLaneInput);
  });
});
