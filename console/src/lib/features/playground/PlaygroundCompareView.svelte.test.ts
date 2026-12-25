import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { mountWithState } from '#test/mount.js';
import PlaygroundCompareView from './PlaygroundCompareView.svelte';
import type { PlaygroundState } from './playgroundState.svelte';

function makeLane(id: string, model: string, running = false) {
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

function makePlayground(
  initialLanes = [makeLane('l1', 'route-a'), makeLane('l2', 'route-b'), makeLane('l3', 'route-c')]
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
    const playground = makePlayground();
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
    const playground = makePlayground();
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
    const playground = makePlayground([makeLane('l1', 'route-a', true), makeLane('l2', 'route-b', false)]);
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

    const followUpInput = target.querySelector<HTMLInputElement>('.followup-input')!;
    expect(document.activeElement).toBe(followUpInput);
  });
});
