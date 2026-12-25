import { describe, expect, it, vi } from 'vitest';
import { mountWithState } from '#test/mount.js';
import PlaygroundCompareView from './PlaygroundCompareView.svelte';
import type { PlaygroundState } from './playgroundState.svelte';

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

function makeLane(override: LaneOverride) {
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

function makeComparePlayground(lanes: ReturnType<typeof makeLane>[]) {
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
      makeLane({
        id: 'lane-1',
        model: 'route-fast',
        ttftMs: 120,
        latencyMs: 900,
        estimatedCost: '0.0042',
        totalTokens: 250
      }),
      makeLane({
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
      makeLane({ id: 'lane-1', model: 'route-a', ttftMs: null, latencyMs: null, estimatedCost: null }),
      makeLane({ id: 'lane-2', model: 'route-b', ttftMs: null, latencyMs: null, estimatedCost: null })
    ]);

    const { target } = mountWithState(PlaygroundCompareView, { playground: playground as unknown as PlaygroundState });

    expect(target.querySelectorAll('.metric-best')).toHaveLength(0);
    expect(target.querySelectorAll('.metric-best-cue')).toHaveLength(0);
  });
});
