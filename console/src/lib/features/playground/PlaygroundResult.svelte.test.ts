import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { evalKeys } from '#lib/features/agents/publications/evalApi.js';
import { findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import PlaygroundResult from './PlaygroundResult.svelte';
import type { PlaygroundState } from './playgroundState.svelte';

function makePlayground(overrides: Record<string, unknown> = {}) {
  const state = $state({
    hasStream: false,
    streaming: false,
    streamText: '',
    streamAssistantText: '',
    streamDone: null as { id?: string; model?: string; usage?: Record<string, number> } | null,
    streamToolExecutions: [] as Array<Record<string, unknown>>,
    streamProblem: null as string | null,
    mutation: {
      isPending: false,
      isError: false,
      error: null as unknown,
      data: undefined as Record<string, unknown> | undefined
    },
    completedRequest: null,
    publicMode: null as 'native' | 'audio' | 'strict' | null,
    publicBusy: null as string | null,
    publicError: null as string | null,
    publicLatencyMs: null as number | null,
    nativeResult: null,
    audioResult: null,
    strictPending: null as Record<string, unknown> | null,
    strictTurns: [],
    strictActiveIndex: 0,
    strictActiveTurn: null,
    strictToolCalls: [],
    strictToolResults: [],
    strictRoute: '',
    standardToolResults: [] as string[],
    publicApiKey: '',
    running: false,
    recoverStrict: vi.fn(),
    selectStrictTurn: vi.fn(),
    continueStrict: vi.fn(),
    continueToolCalls: vi.fn(),
    approveToolsAndRerun: vi.fn(),
    ...overrides
  });
  return state;
}

describe('PlaygroundResult live regions', () => {
  it('omits aria-live on the outer section and announces stream lifecycle once without re-announcing chunks', () => {
    const playground = makePlayground();
    const { target } = mountWithState(PlaygroundResult, { playground: playground as unknown as PlaygroundState });

    const section = target.querySelector('section.result')!;
    expect(section.getAttribute('aria-live')).toBeNull();

    const statusNode = section.querySelector(':scope > p.sr-only[role="status"]')!;
    expect(statusNode).not.toBeNull();
    expect(statusNode.getAttribute('aria-atomic')).toBe('true');
    expect(statusNode.textContent).toBe('');

    // Streaming starts: lifecycle node announces once, skeleton is hidden from AT.
    playground.hasStream = true;
    playground.streaming = true;
    flushSync();
    expect(statusNode.textContent).toBe('Streaming response…');
    const visibleStatusNodes = [...section.querySelectorAll('[role="status"]')].filter(
      (node) => !node.closest('[aria-hidden="true"]')
    );
    expect(visibleStatusNodes).toEqual([statusNode]);

    // Streaming chunks arrive: CodeBlock is outside any live region and status text stays unchanged.
    playground.streamAssistantText = 'chunk-1';
    flushSync();
    const codeBlock = target.querySelector('[data-testid="stream-text"]')!;
    expect(codeBlock).not.toBeNull();
    expect(codeBlock.closest('[aria-live], [role="status"], [role="alert"]')).toBeNull();
    expect(target.querySelector('.inline-status')?.getAttribute('role')).toBeNull();
    expect(statusNode.textContent).toBe('Streaming response…');

    playground.streamAssistantText = 'chunk-1chunk-2';
    flushSync();
    expect(statusNode.textContent).toBe('Streaming response…');

    // Stream completes: lifecycle node transitions once to completion.
    playground.streaming = false;
    playground.streamDone = { id: 'resp-1', model: 'gpt-4o', usage: { total_tokens: 10 } };
    flushSync();
    expect(statusNode.textContent).toBe('Streaming response complete.');

    // Stream error: lifecycle node clears and Callout alert announces the error.
    playground.streamDone = null;
    playground.streamProblem = 'Upstream timeout';
    flushSync();
    expect(statusNode.textContent).toBe('');
    expect(section.querySelector('.callout.danger[role="alert"]')?.textContent).toContain('Upstream timeout');
  });

  it('announces non-streaming completion, empty responses, and refusal Callout with live="assertive"', () => {
    const playground = makePlayground();
    const { target } = mountWithState(PlaygroundResult, { playground: playground as unknown as PlaygroundState });
    const statusNode = target.querySelector('section.result > p.sr-only[role="status"]')!;

    // Normal completion
    playground.mutation.data = { id: 'resp-1', model: 'gpt-4o', output_text: 'Hello', latency_ms: 42 };
    flushSync();
    expect(statusNode.textContent).toBe('Response complete.');

    // Empty response completion
    playground.mutation.data = { id: 'resp-2', model: 'gpt-4o', latency_ms: 15 };
    flushSync();
    expect(statusNode.textContent).toBe('Response complete. No content returned.');

    // Refusal renders warning Callout directly with role="alert" (no wrapper div[role="alert"])
    playground.mutation.data = {
      id: 'resp-3',
      model: 'gpt-4o',
      refusal: 'Cannot comply with request.',
      latency_ms: 20
    };
    flushSync();
    const refusalCallout = target.querySelector('.callout.warning[role="alert"]');
    expect(refusalCallout).not.toBeNull();
    expect(refusalCallout?.parentElement?.getAttribute('role')).toBeNull();
    expect(refusalCallout?.textContent).toContain('Cannot comply with request.');
  });

  it('renders strict pending recovery warning Callout with live="polite" without a wrapper div', () => {
    const playground = makePlayground({
      publicMode: 'strict',
      strictPending: { submission: 'sub-1', request: {}, route: 'strict-route' }
    });
    const { target } = mountWithState(PlaygroundResult, { playground: playground as unknown as PlaygroundState });

    const recoveryCallout = target.querySelector('.callout.warning[role="status"]');
    expect(recoveryCallout).not.toBeNull();
    expect(recoveryCallout?.getAttribute('aria-live')).toBe('polite');
    expect(recoveryCallout?.parentElement?.getAttribute('role')).toBeNull();
    expect(recoveryCallout?.textContent).toContain('Recover the same submission');
  });
});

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

describe('PlaygroundResult telemetry deduplication', () => {
  it('shows latency, TTFT, total tokens, and cost once in metrics bar for non-streaming results', () => {
    const playground = makePlayground({
      mutation: {
        isPending: false,
        isError: false,
        error: null,
        data: {
          id: 'resp-1',
          model: 'support-chat',
          provider_model: 'gpt-4o-mini',
          finish_reason: 'stop',
          output_text: 'Hello',
          ttft_ms: 120,
          latency_ms: 480,
          estimated_cost: '0.0012',
          currency: 'USD',
          usage: { input_tokens: 50, cached_input_tokens: 10, output_tokens: 30, reasoning_tokens: 5, total_tokens: 80 }
        }
      }
    });
    const { target } = mountWithState(PlaygroundResult, { playground: playground as unknown as PlaygroundState });

    const metricsBar = target.querySelector('[data-testid="result-metrics-bar"]');
    expect(metricsBar?.textContent).toContain('TTFT 120 ms');
    expect(metricsBar?.textContent).toContain('Latency 480 ms');
    expect(metricsBar?.textContent).toContain('Tokens 80');
    expect(metricsBar?.textContent).toContain('$0.0012');

    // No duplicate latency StatusBadge in header when metrics bar is visible
    expect(target.querySelector('.result-heading-controls .badge')).toBeNull();

    // Facts list keeps non-duplicated metadata and granular token breakdowns only
    const terms = [...target.querySelectorAll('dl dt')].map((dt) => dt.textContent?.trim());
    expect(terms).toEqual([
      'Response ID',
      'Route',
      'Provider model',
      'Finish reason',
      'Input tokens',
      'Cached input tokens',
      'Output tokens',
      'Reasoning tokens'
    ]);
  });

  it('shows latency, TTFT, total tokens, and cost once in metrics bar for streaming results', () => {
    const playground = makePlayground({
      hasStream: true,
      streaming: false,
      streamAssistantText: 'Streamed reply',
      streamDone: {
        id: 'resp-stream-1',
        model: 'support-chat',
        provider_model: 'gpt-4o-mini',
        finish_reason: 'stop',
        ttft_ms: 95,
        latency_ms: 410,
        estimated_cost: '0.0008',
        currency: 'USD',
        usage: { input_tokens: 20, output_tokens: 15, total_tokens: 35 }
      }
    });
    const { target } = mountWithState(PlaygroundResult, { playground: playground as unknown as PlaygroundState });

    const metricsBar = target.querySelector('[data-testid="result-metrics-bar"]');
    expect(metricsBar?.textContent).toContain('TTFT 95 ms');
    expect(metricsBar?.textContent).toContain('Latency 410 ms');
    expect(metricsBar?.textContent).toContain('Tokens 35');
    expect(metricsBar?.textContent).toContain('$0.0008');

    expect(target.querySelector('.result-heading-controls .badge')).toBeNull();

    const terms = [...target.querySelectorAll('dl dt')].map((dt) => dt.textContent?.trim());
    expect(terms).toEqual(['Response ID', 'Route', 'Provider model', 'Finish reason', 'Input tokens', 'Output tokens']);
  });

  it('retains the header latency badge when metrics bar is absent in native or audio modes', () => {
    const playground = makePlayground({
      publicMode: 'audio',
      publicLatencyMs: 325,
      audioResult: { route: 'whisper-route', format: 'json', text: '{"text":"Hello"}' }
    });
    const { target } = mountWithState(PlaygroundResult, { playground: playground as unknown as PlaygroundState });

    expect(target.querySelector('[data-testid="result-metrics-bar"]')).toBeNull();
    expect(target.querySelector('.result-heading-controls')?.textContent).toContain('325 ms');
  });
});

describe('PlaygroundResult standard tool loop continuation', () => {
  it('renders interactive mock tool result inputs and submits standard tool calls', () => {
    const continueToolCalls = vi.fn();
    const playground = makePlayground({
      standardToolResults: [''],
      continueToolCalls,
      mutation: {
        isPending: false,
        isError: false,
        error: null,
        data: {
          id: 'resp-tool-1',
          model: 'support-chat',
          output_text: '',
          latency_ms: 150,
          tool_calls: [{ id: 'call_1', name: 'get_weather', arguments: '{"city":"Paris"}' }]
        }
      }
    });
    const { target } = mountWithState(
      PlaygroundResult,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    const card = target.querySelector('[data-testid="standard-tool-call-0"]');
    expect(card?.textContent).toContain('get_weather');
    expect(card?.textContent).toContain('call_1');

    const submitBtn = findButton(target, 'Submit tool results')!;
    expect(submitBtn.disabled).toBe(true);

    const resultField = findControl(target, 'Mock result for call 1 (get_weather)', HTMLTextAreaElement);
    setFieldValue(resultField, '{"temp_c":22}');
    expect(playground.standardToolResults[0]).toBe('{"temp_c":22}');
    expect(submitBtn.disabled).toBe(false);

    submitBtn.click();
    expect(continueToolCalls).toHaveBeenCalledOnce();
  });
});

describe('PlaygroundResult tool execution timeline', () => {
  it('renders ordered tool calls, validation errors, outputs, and approval action', () => {
    const approveToolsAndRerun = vi.fn();
    const playground = makePlayground({
      approveToolsAndRerun,
      mutation: {
        isPending: false,
        isError: false,
        error: null,
        data: {
          id: 'resp-tools-1',
          model: 'support-chat',
          output_text: 'Checked ticket and paused before closing.',
          latency_ms: 210,
          tool_executions: [
            {
              turn: 1,
              tool_call_id: 'call-1',
              tool_name: 'lookup_ticket',
              arguments: '{"id":"123"}',
              valid: true,
              executed: true,
              status: 'executed',
              source_kind: 'toolset',
              source_name: 'Support tools',
              classification: 'read_only',
              output: '{"status":"open"}',
              latency_ms: 15
            },
            {
              turn: 2,
              tool_call_id: 'call-2',
              tool_name: 'close_ticket',
              arguments: '{"id":123}',
              valid: false,
              executed: false,
              status: 'validation_failed',
              source_kind: 'toolset',
              source_name: 'Support tools',
              validation_errors: ['id: expected string, got number'],
              latency_ms: 0
            },
            {
              turn: 3,
              tool_call_id: 'call-3',
              tool_name: 'close_ticket',
              arguments: '{"id":"123"}',
              valid: true,
              executed: false,
              status: 'approval_required',
              source_kind: 'toolset',
              source_name: 'Support tools',
              classification: 'approval_required',
              error_message: 'Live execution requires explicit approval for non-read-only tool "close_ticket".',
              latency_ms: 0
            }
          ]
        }
      }
    });

    const { target } = mountWithState(PlaygroundResult, { playground: playground as unknown as PlaygroundState });

    const timeline = target.querySelector('[data-testid="tool-execution-timeline"]');
    expect(timeline).not.toBeNull();
    const items = timeline!.querySelectorAll('.tool-exec-item');
    expect(items).toHaveLength(3);
    expect(items[0]?.textContent).toContain('Turn 1');
    expect(items[0]?.textContent).toContain('lookup_ticket');
    expect(items[0]?.textContent).toContain('{"status":"open"}');
    expect(items[1]?.textContent).toContain('id: expected string, got number');
    expect(items[2]?.textContent).toContain('Approval required');
    expect(timeline!.textContent).toContain('can modify data or external state');
    expect(timeline!.textContent).not.toContain('read_only');

    const approveBtn = [...timeline!.querySelectorAll('button')].find((btn) =>
      btn.textContent?.includes('Approve close_ticket')
    )!;
    expect(approveBtn).not.toBeNull();
    approveBtn.click();
    expect(approveToolsAndRerun).toHaveBeenCalledExactlyOnceWith(['close_ticket']);
  });
});

it.each(['Save test case', 'Cancel'])('returns focus to the dataset disclosure after %s', async (label) => {
  serve(
    routes({
      'GET /api/v1/evals/datasets': { items: [{ id: 'cases', name: 'Cases', item_count: 0 }] },
      'POST /api/v1/evals/datasets/cases/items': { id: 'item-1' }
    }),
    ['read', 'configure']
  );
  const playground = makePlayground({
    completedRequest: { input: 'Hi' },
    mutation: { data: { output_text: 'Hello' } }
  });
  const { target } = mountWithState(
    PlaygroundResult,
    { playground: playground as unknown as PlaygroundState },
    { attach: true }
  );
  const trigger = findButton(target, 'Save to dataset')!;
  expect(trigger.getAttribute('aria-expanded')).toBe('false');
  trigger.click();
  await eventually(() => expect(findControl(target, 'Target dataset', HTMLSelectElement).value).toBe('cases'));
  expect(trigger.getAttribute('aria-expanded')).toBe('true');
  expect(trigger.getAttribute('aria-controls')).toBe(target.querySelector('[data-testid=save-to-dataset-panel]')?.id);
  const button = findButton(target, label)!;
  button.focus();
  button.click();
  await eventually(() => expect(document.activeElement).toBe(trigger));
  expect(trigger.getAttribute('aria-expanded')).toBe('false');
  expect(trigger.hasAttribute('aria-controls')).toBe(false);
});

describe('PlaygroundResult dataset query integration', () => {
  it('fetches datasets lazily only when the disclosure opens and surfaces load errors', async () => {
    let fetchCount = 0;
    serve(
      routes({
        'GET /api/v1/evals/datasets': () => {
          fetchCount += 1;
          return json({ detail: 'Dataset service down' }, 503);
        }
      }),
      ['read', 'configure']
    );

    const playground = makePlayground({
      completedRequest: { input: 'Hi', model: 'support-chat' },
      evaluationContext: { projectId: 'proj-1', variables: {} },
      mutation: { data: { output_text: 'Hello' } }
    });

    const { target } = mountWithState(
      PlaygroundResult,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    expect(fetchCount).toBe(0);

    findButton(target, 'Save to dataset')!.click();
    flushSync();

    await eventually(() => {
      expect(fetchCount).toBe(1);
      expect(target.querySelector('[data-testid="save-to-dataset-panel"] .callout.danger')?.textContent).toContain(
        'Dataset service down'
      );
    });
  });

  it('syncs scoped and unscoped dataset caches on create without invalidating datasetItems and keeps selection when item save fails', async () => {
    const existing = { id: 'ds-existing', project_id: 'proj-1', name: 'Existing', item_count: 2 };
    const created = { id: 'ds-new', project_id: 'proj-1', name: 'Playground Eval', item_count: 0 };

    serve(
      routes({
        'GET /api/v1/evals/datasets': () => json({ items: [existing] }),
        'POST /api/v1/evals/datasets': () => json(created, 201),
        'POST /api/v1/evals/datasets/ds-new/items': () => json({ detail: 'Item save failed' }, 500)
      }),
      ['read', 'configure']
    );

    const playground = makePlayground({
      completedRequest: { input: 'Prompt text', model: 'support-chat' },
      evaluationContext: { projectId: 'proj-1', variables: { tier: 'pro' } },
      mutation: { data: { output_text: 'Model reply' } }
    });

    const { target, client } = mountWithState(
      PlaygroundResult,
      { playground: playground as unknown as PlaygroundState },
      {
        attach: true,
        configureClient: (queryClient) => {
          queryClient.setQueryData(evalKeys.datasets(), { items: [existing] });
          queryClient.setQueryData(evalKeys.datasetItems(existing.id), { items: [{ id: 'item-1' }] });
        }
      }
    );

    findButton(target, 'Save to dataset')!.click();
    flushSync();

    await eventually(() => expect(findControl(target, 'Target dataset', HTMLSelectElement).value).toBe('ds-existing'));

    setFieldValue(findControl(target, 'Target dataset', HTMLSelectElement), '', 'change');
    setFieldValue(findControl(target, 'New dataset name', HTMLInputElement), 'Playground Eval');

    const invalidateSpy = vi.spyOn(client, 'invalidateQueries');
    findButton(target, 'Save test case')!.click();
    flushSync();

    await eventually(() =>
      expect(target.querySelector('[data-testid="save-to-dataset-panel"] .callout.danger')?.textContent).toContain(
        'Item save failed'
      )
    );

    expect(findControl(target, 'Target dataset', HTMLSelectElement).value).toBe('ds-new');
    expect(client.getQueryData<{ items: Array<{ id: string }> }>(evalKeys.datasets('proj-1'))?.items[0]?.id).toBe(
      'ds-new'
    );
    expect(client.getQueryData<{ items: Array<{ id: string }> }>(evalKeys.datasets())?.items[0]?.id).toBe('ds-new');
    expect(client.getQueryState(evalKeys.datasets('proj-1'))?.isInvalidated).toBe(true);
    expect(client.getQueryState(evalKeys.datasets())?.isInvalidated).toBe(true);
    expect(client.getQueryState(evalKeys.datasetItems(existing.id))?.isInvalidated).toBe(false);
    expect(invalidateSpy).toHaveBeenCalledWith({
      queryKey: evalKeys.datasets('proj-1'),
      exact: true,
      refetchType: 'none'
    });
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: evalKeys.datasets(), exact: true, refetchType: 'none' });
  });
});
