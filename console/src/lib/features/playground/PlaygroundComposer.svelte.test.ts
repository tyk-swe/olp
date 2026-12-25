import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { findButton, mountWithState } from '#test/mount.js';
import PlaygroundComposer from './PlaygroundComposer.svelte';
import type { PlaygroundState } from './playgroundState.svelte';

function makePlayground(messages: { role: 'user' | 'assistant'; content: string }[]) {
  const state = $state({
    composer: 'basic' as const,
    mode: 'text' as const,
    operation: 'generation' as const,
    activeOperation: 'generation' as const,
    operationKnown: true,
    strictSelected: false,
    surface: 'openai' as const,
    model: 'support-chat',
    templateKey: '',
    systemPrompt: '',
    temperature: '',
    topP: '',
    maxOutputTokens: '',
    input: '',
    toolsJson: '',
    schemaJson: '',
    rawJson: '',
    publicApiKey: '',
    nativeDialect: '',
    audioFiles: undefined,
    audioPrompt: '',
    audioTemperature: '',
    audioFormat: 'json',
    streamEnabled: false,
    streaming: false,
    streamCheck: 'idle' as const,
    streamCheckMessage: '',
    running: false,
    canCancel: false,
    hasOutput: false,
    validationError: '',
    validationField: null,
    routing: {
      strategy: 'balanced',
      prefer_providers: [],
      exclude_providers: [],
      max_latency_ms: '',
      max_cost_per_million: ''
    },
    messages,
    dryRunOpen: false,
    simulateKeyId: '',
    simulateSeed: '',
    simulationError: '',
    inspectDialect: '',
    apiKeys: { data: [] },
    simulation: { isPending: false },
    explain: vi.fn(),
    routes: { data: [], isPending: false, isError: false, error: null, refetch: vi.fn() },
    plan: {
      kind: 'composer' as const,
      inspection: { surface: 'openai' as const, registeredNative: false, dialect: '', dialects: [] },
      submissionError: null
    },
    submit: vi.fn(),
    cancel: vi.fn(),
    clearResult: vi.fn(),
    applyTemplate: vi.fn(),
    toggleStream: vi.fn(),
    appendMessage(role: 'user' | 'assistant', content: string) {
      state.messages = [...state.messages, { role, content }];
    },
    updateMessage(index: number, patch: Partial<{ role: 'user' | 'assistant'; content: string }>) {
      state.messages = state.messages.map((msg, i) => (i === index ? { ...msg, ...patch } : msg));
    },
    removeMessage(index: number) {
      state.messages = state.messages.filter((_, i) => i !== index);
    },
    clearThread() {
      state.messages = [];
    }
  });
  return state;
}

describe('PlaygroundComposer focus handoff', () => {
  it('focuses the Prompt textarea when Clear thread unmounts the thread section', async () => {
    const playground = makePlayground([
      { role: 'user', content: 'Hello' },
      { role: 'assistant', content: 'Hi there' }
    ]);
    const { target } = mountWithState(
      PlaygroundComposer,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    const clearBtn = findButton(target, 'Clear thread')!;
    clearBtn.focus();
    clearBtn.click();
    flushSync();
    await Promise.resolve();

    const promptTextarea = target.querySelector<HTMLTextAreaElement>('textarea[data-prompt-input]')!;
    expect(target.querySelector('.thread-section')).toBeNull();
    expect(document.activeElement).toBe(promptTextarea);
  });

  it('focuses the next remaining Remove turn button and falls back to the Prompt textarea on last turn removal', async () => {
    const playground = makePlayground([
      { role: 'user', content: 'Turn 1' },
      { role: 'assistant', content: 'Turn 2' }
    ]);
    const { target } = mountWithState(
      PlaygroundComposer,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    const removeButtons = () => target.querySelectorAll<HTMLButtonElement>('[data-remove-turn]');
    expect(removeButtons()).toHaveLength(2);

    // Remove first turn -> focuses the remaining turn's remove button
    removeButtons()[0]!.focus();
    removeButtons()[0]!.click();
    flushSync();
    await Promise.resolve();

    expect(removeButtons()).toHaveLength(1);
    expect(document.activeElement).toBe(removeButtons()[0]);

    // Remove last turn -> focuses the Prompt textarea
    removeButtons()[0]!.focus();
    removeButtons()[0]!.click();
    flushSync();
    await Promise.resolve();

    const promptTextarea = target.querySelector<HTMLTextAreaElement>('textarea[data-prompt-input]')!;
    expect(document.activeElement).toBe(promptTextarea);
  });
});
