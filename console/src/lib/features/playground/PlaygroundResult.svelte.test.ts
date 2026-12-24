import { expect, it, vi } from 'vitest';
import { mountWithState } from '#test/mount.js';
import PlaygroundResult from './PlaygroundResult.svelte';
import type { PlaygroundState } from './playgroundState.svelte';

it('exposes Ready continuation branches as a labeled group', () => {
  const selectStrictTurn = vi.fn();
  const turns = [
    {
      submission: 'sub-1',
      observations: [],
      assistant: {
        content: 'First turn',
        tool_calls: [{ id: 'call-1', type: 'function', function: { name: 'lookup', arguments: '{}' } }]
      },
      nativeUsageRaw: ''
    },
    {
      submission: 'sub-2',
      observations: [],
      assistant: { content: 'Final answer', tool_calls: [] },
      nativeUsageRaw: ''
    }
  ];

  const playground = {
    mutation: { data: undefined, isPending: false, isError: false, error: null },
    publicMode: 'strict',
    publicBusy: null,
    publicError: '',
    publicLatencyMs: null,
    publicApiKey: 'test-key',
    strictPending: false,
    strictTurns: turns,
    strictActiveIndex: 0,
    strictActiveTurn: turns[0],
    strictToolCalls: [],
    strictToolResults: {},
    selectStrictTurn,
    recoverStrict: vi.fn(),
    submitStrictToolResults: vi.fn(),
    canContinueStrict: false,
    canReplay: false,
    replayBusy: false,
    explanation: null
  } as unknown as PlaygroundState;

  const { target } = mountWithState(PlaygroundResult, { playground });

  const branches = target.querySelector<HTMLElement>('.branches');
  expect(branches).not.toBeNull();
  expect(branches?.getAttribute('role')).toBe('group');
  expect(branches?.getAttribute('aria-label')).toBe('Ready continuation branches');

  const buttons = [...(branches?.querySelectorAll('button') ?? [])];
  expect(buttons).toHaveLength(2);
  buttons[1].click();
  expect(selectStrictTurn).toHaveBeenCalledExactlyOnceWith(1);
});
