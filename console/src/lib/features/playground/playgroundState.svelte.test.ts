import { afterEach, describe, expect, it, onTestFinished, vi } from 'vitest';
import { flushSync, getAllContexts, mount, unmount, type Component } from 'svelte';
import { json, route, serve } from '#lib/session/test/transport.js';
import { visibleLabel } from '#test/a11y.js';
import { eventually } from '#test/eventually.js';
import { findControl, mountState, setFieldValue } from '#test/mount.js';
import { clickButton, mountWithState } from '#test/mount.js';
import { listRoutes, type ActiveRoute } from '#lib/domain/routes/api.js';
import { simulateRouting } from '#lib/domain/routes/simulation.js';
import { continuationVersion } from './browserContinuation';
import {
  isFirstRequestVerified,
  resetFirstRequestVerification
} from '#lib/features/overview/setupVerification.svelte.js';
import PlaygroundCompareView from './PlaygroundCompareView.svelte';
import PlaygroundComposer from './PlaygroundComposer.svelte';
import PlaygroundExportDialog from './PlaygroundExportDialog.svelte';
import PlaygroundPage from './PlaygroundPage.svelte';
import PlaygroundResult from './PlaygroundResult.svelte';
import RealtimeTrace from './RealtimeTrace.svelte';
import { orderCompareRouteSlugs, PlaygroundState } from './playgroundState.svelte';
import { playgroundResponse } from './test/fixtures';

vi.mock(import('#lib/domain/routes/api.js'), async (importOriginal) => {
  const actual = await importOriginal();
  const listRoutes = vi.fn().mockResolvedValue([]);
  return {
    ...actual,
    listRoutes,
    routeQueries: {
      ...actual.routeQueries,
      all: () => ({
        ...actual.routeQueries.all(),
        queryFn: ({ signal }: { signal: AbortSignal }) => listRoutes(signal)
      })
    }
  };
});
vi.mock(import('#lib/domain/routes/simulation.js'), async (importOriginal) => ({
  ...(await importOriginal()),
  simulateRouting: vi.fn().mockResolvedValue([])
}));
vi.mock(import('#lib/domain/api-keys/api.js'), async (importOriginal) => {
  const actual = await importOriginal();
  const listApiKeys = vi.fn().mockResolvedValue([]);
  return {
    ...actual,
    listApiKeys,
    apiKeyQueries: {
      ...actual.apiKeyQueries,
      all: () => ({
        ...actual.apiKeyQueries.all(),
        queryFn: ({ signal }: { signal: AbortSignal }) => listApiKeys(signal)
      })
    }
  };
});

afterEach(() => {
  vi.mocked(listRoutes).mockResolvedValue([]);
  vi.mocked(simulateRouting).mockResolvedValue([]);
  resetFirstRequestVerification();
});

function playground(): PlaygroundState {
  return mountState(() => new PlaygroundState()).value;
}

function mountInHarness(components: readonly Component[], options: { attachToBody?: boolean } = {}): HTMLDivElement {
  const mounted = mountState(
    ({ target }) => {
      const context = getAllContexts();
      return components.map((component) => mount(component, { target, context }));
    },
    { attach: options.attachToBody }
  );
  onTestFinished(async () => {
    await Promise.all(mounted.value.map((component) => unmount(component)));
  });
  return mounted.target;
}

function submitEvent(): SubmitEvent {
  return new SubmitEvent('submit', { cancelable: true });
}

function strictRouteFixture(slug = 'strict-tools') {
  return {
    id: 'route-strict-1',
    slug,
    state: 'active',
    latest_revision: {
      id: 'rev-1',
      revision: 1,
      fidelity: { mode: 'strict' },
      operations: ['generation', 'embeddings']
    }
  } as unknown as Awaited<ReturnType<typeof listRoutes>>[number];
}

describe('playground composer', () => {
  it('renders top-level Live playground and Realtime trace tabs and omits Realtime from Operation', () => {
    serve(() => json({}));
    const target = mountInHarness([PlaygroundPage], { attachToBody: true });
    const tabLinks = Array.from(target.querySelectorAll('nav[aria-label="Playground"] a')).map((a) =>
      a.textContent?.trim()
    );
    expect(tabLinks).toEqual(['Live playground', 'Realtime trace']);

    findControl(target, 'Advanced').click();
    flushSync();
    const operationSelect = findControl(target, 'Operation', HTMLSelectElement);
    const values = Array.from(operationSelect.options).map((option) => option.value);
    expect(values).not.toContain('realtime');
  });

  it('shows the surface of the selected Decisions dialect inline without secondary cards', () => {
    serve(() => json({}));
    const target = mountInHarness([PlaygroundPage], { attachToBody: true });
    const control = (name: string) => findControl(target, name, HTMLSelectElement);
    const select = (label: string, value: string) => setFieldValue(control(label), value);
    findControl(target, 'Advanced').click();
    flushSync();
    select('Operation', 'decision');
    const surface = control('Client surface');
    expect(surface).toHaveProperty('value', 'openai');
    select('Registered native dialect', 'gemini-decisions');
    expect(surface).toHaveProperty('value', 'gemini');
    select('Registered native dialect', 'systemone');
    expect(surface).toHaveProperty('value', 'openai');
    expect(target.querySelectorAll('section.card.stack-card')).toHaveLength(0);
  });

  it.each([
    ['search', 'tavily-search', 'native'],
    ['search', 'exa-search', 'native'],
    ['search', 'parallel-search', 'native'],
    ['search', 'brave-search', 'native'],
    ['search', 'perplexity-search', 'openai'],
    ['ocr', 'azure-document-intelligence-ocr', 'native'],
    ['ocr', 'vertex-document-processing-ocr', 'native'],
    ['ocr', 'mistral-ocr', 'openai']
  ])('inspects %s with %s on %s', async (operation, dialect, surface) => {
    const handler = vi.fn(async (request: Request) => {
      route(request, 'POST', '/api/v1/routing/simulate');
      expect(await request.json()).toMatchObject({
        operation: { operation, route: 'route-a', request: expect.any(Object) },
        dialect,
        surface,
        mode: 'unary'
      });
      return json([]);
    });
    serve(handler);
    const state = playground();
    state.model = 'route-a';
    state.composer = 'advanced';
    state.applyTemplate(dialect);

    await state.explain();

    expect(handler).toHaveBeenCalledOnce();
    expect(state.simulationError).toBe('');
  });

  it('rejects a submission without a route or prompt before dispatch', async () => {
    const handler = vi.fn(() => json({}));
    serve(handler);
    const state = playground();
    const event = submitEvent();

    await state.submit(event);
    expect(event.defaultPrevented).toBe(true);
    expect(state.validationError).toBe('Enter an active route slug.');
    state.model = 'route-a';
    await state.submit(submitEvent());
    expect(state.validationError).toBe('Enter a prompt.');
    expect(handler).not.toHaveBeenCalled();
  });

  it('sends the composed request and displays its response', async () => {
    const handler = vi.fn(async (request: Request) => {
      route(request, 'POST', '/api/v1/playground');
      expect(await request.json()).toMatchObject({
        model: 'route-a',
        input: 'Hello',
        surface: 'openai',
        routing: {},
        temperature: 0.5,
        max_output_tokens: 100
      });
      return json(playgroundResponse('Hello back'));
    });
    serve(handler);
    const state = playground();
    state.model = ' route-a ';
    state.input = 'Hello';
    state.temperature = '0.5';
    state.maxOutputTokens = '100';

    await state.submit(submitEvent());

    expect(handler).toHaveBeenCalledOnce();
    expect(state.completedRequest?.model).toBe('route-a');
    await eventually(() => expect(state.mutation.data?.output_text).toBe('Hello back'));
    expect(isFirstRequestVerified()).toBe(true);
  });

  it('preselects the model slug when initialized with a route parameter', () => {
    serve(() => json({}));
    const state = mountState(() => new PlaygroundState('support-chat')).value;
    expect(state.model).toBe('support-chat');
    expect(state.composer).toBe('basic');
    expect(state.surface).toBe('openai');
    expect(state.operation).toBe('generation');
  });

  it('selects an exact route before the longest valid wildcard and keeps concrete model names in Compare', async () => {
    const routes = ['team/*', 'team/models/*', 'team/models/exact'].map((slug, index) => ({
      ...strictRouteFixture(slug),
      id: String(index),
      latest_revision: { operations: ['generation'], fidelity: { mode: index === 1 ? 'strict' : 'transformed' } }
    })) as unknown as Awaited<ReturnType<typeof listRoutes>>;
    vi.mocked(listRoutes).mockResolvedValue(routes);
    serve(() => json({}));
    const state = playground();
    await eventually(() => expect(state.routes.data).toHaveLength(3));
    state.model = 'team/models/vendor/model:v1';
    expect(state.selectedRoute?.slug).toBe('team/models/*');
    expect(state.plan.kind).toBe('strict');
    state.setViewMode('compare');
    expect(state.compare.lanes.map((lane) => lane.model)).toEqual(['team/models/vendor/model:v1', 'team/models/exact']);
    state.setViewMode('single');
    state.model = 'team/models/exact';
    expect(state.selectedRoute?.slug).toBe('team/models/exact');
    expect(state.plan.kind).toBe('composer');
    for (const invalid of ['team/*', 'team/models/', 'team/models/-invalid', 'team/models/../x']) {
      state.model = invalid;
      expect(state.selectedRoute).toBeUndefined();
    }
    expect(orderCompareRouteSlugs(['team/*', 'team/models/exact'], 'team/*')).toEqual(['team/models/exact']);
  });

  it('hydrates route, surface, and operation parameters, switching to advanced composer for non-generation operations', () => {
    serve(() => json({}));
    const anthropicGeneration = mountState(
      () => new PlaygroundState({ route: 'support-chat', surface: 'anthropic', operation: 'generation' })
    ).value;
    expect(anthropicGeneration.model).toBe('support-chat');
    expect(anthropicGeneration.composer).toBe('basic');
    expect(anthropicGeneration.surface).toBe('anthropic');
    expect(anthropicGeneration.operation).toBe('generation');

    const embeddingsNative = mountState(
      () => new PlaygroundState({ route: 'embed-prod', surface: 'native', operation: 'embeddings' })
    ).value;
    expect(embeddingsNative.model).toBe('embed-prod');
    expect(embeddingsNative.composer).toBe('advanced');
    expect(embeddingsNative.operation).toBe('embeddings');
    expect(embeddingsNative.surface).toBe('openai');
    expect(embeddingsNative.templateKey).toBe('embeddings');

    const tokenCountGemini = mountState(
      () => new PlaygroundState({ route: 'count-route', surface: 'gemini', operation: 'token_count' })
    ).value;
    expect(tokenCountGemini.composer).toBe('advanced');
    expect(tokenCountGemini.operation).toBe('token_count');
    expect(tokenCountGemini.surface).toBe('gemini');
  });

  it('validates Top P and includes Basic instructions and sampling controls in the strict Chat request', async () => {
    vi.mocked(listRoutes).mockResolvedValue([strictRouteFixture()]);
    const bodies: unknown[] = [];
    serve(async (request) => {
      bodies.push(await request.json());
      return json({ error: { code: 'target_capability' } }, 400);
    });
    const state = playground();
    state.model = 'strict-tools';
    await eventually(() => expect(state.strictSelected).toBe(true));
    state.publicApiKey = 'olp_strict_key';
    state.input = 'Weather in Paris?';
    state.systemPrompt = 'Use short sentences.';
    state.topP = '1.1';

    await state.submit(submitEvent());
    expect(state.validationField).toBe('topP');
    expect(bodies).toHaveLength(0);

    state.topP = '0';
    await state.submit(submitEvent());
    expect(bodies).toMatchObject([
      {
        top_p: 0,
        messages: [
          { role: 'system', content: 'Use short sentences.' },
          { role: 'user', content: 'Weather in Paris?' }
        ]
      }
    ]);
  });

  it('runs a strict route in Basic mode and renders continuation results in the unified result pane', async () => {
    vi.mocked(listRoutes).mockResolvedValue([strictRouteFixture('strict-tools')]);
    const handle = `continuation_${'a'.repeat(32)}`;
    const sse =
      `data: ${JSON.stringify({
        olp: { version: continuationVersion, observation: { index: 0, type: 'thinking', phase: 'end' } },
        choices: []
      })}\n\n` +
      `data: ${JSON.stringify({
        olp: {
          version: continuationVersion,
          ready: true,
          handle,
          observation: { index: 1, type: 'tool_use', phase: 'end', name: 'get_weather' }
        },
        choices: [
          {
            delta: {
              role: 'assistant',
              tool_calls: [
                {
                  index: 0,
                  id: 'call_1',
                  type: 'function',
                  function: { name: 'get_weather', arguments: '{"city":"Paris"}' }
                }
              ]
            },
            finish_reason: 'tool_calls'
          }
        ]
      })}\n\n` +
      'data: [DONE]\n\n';
    const handler = vi.fn(async (request: Request) => {
      expect(request.method).toBe('POST');
      expect(new URL(request.url).pathname).toBe('/v1/chat/completions');
      expect(request.headers.get('Authorization')).toBe('Bearer olp_strict_key');
      expect(await request.json()).toMatchObject({
        model: 'strict-tools',
        messages: [
          { role: 'user', content: 'My trip starts tomorrow.' },
          { role: 'assistant', content: 'Where are you going?' },
          { role: 'user', content: 'Weather in Paris?' }
        ],
        stream: true
      });
      return new Response(sse, { status: 200, headers: { 'Content-Type': 'text/event-stream' } });
    });
    serve(handler);

    const state = playground();
    state.model = 'strict-tools';
    await eventually(() => expect(state.strictSelected).toBe(true));

    expect(state.plan.kind).toBe('strict');
    expect(state.plan.submissionError).toBe('Enter an inference API key for this route.');

    state.publicApiKey = 'olp_strict_key';
    state.messages = [
      { role: 'user', content: 'My trip starts tomorrow.' },
      { role: 'assistant', content: 'Where are you going?' },
      { role: 'user', content: '  ' }
    ];
    state.input = 'Weather in Paris?';
    expect(state.plan.submissionError).toBeNull();

    await state.submit(submitEvent());

    expect(handler).toHaveBeenCalledOnce();
    expect(state.publicMode).toBe('strict');
    expect(state.strictActiveTurn?.finish).toBe('tool_calls');
    expect(state.strictActiveTurn?.observations).toHaveLength(2);
    expect(state.strictToolCalls[0]?.function.name).toBe('get_weather');
  });

  it('runs a public native operation and stores the structured native result in unified state', async () => {
    const handler = vi.fn(async (request: Request) => {
      expect(request.method).toBe('POST');
      expect(new URL(request.url).pathname).toBe('/native/tavily-search/models/search-route');
      expect(request.headers.get('Authorization')).toBe('Bearer olp_native_key');
      return json({ results: [{ title: 'API gateway', url: 'https://example.test' }] });
    });
    serve(handler);

    const state = playground();
    state.model = 'search-route';
    state.composer = 'advanced';
    state.applyTemplate('tavily-search');
    expect(state.plan.kind).toBe('native');
    expect(state.plan.submissionError).toBe('Enter an inference API key for this route.');

    state.publicApiKey = 'olp_native_key';
    expect(state.plan.submissionError).toBeNull();

    await state.submit(submitEvent());

    expect(handler).toHaveBeenCalledOnce();
    expect(state.publicMode).toBe('native');
    expect(state.nativeResult?.operation).toBe('search');
    expect(state.nativeResult?.dialect).toBe('tavily-search');
    expect(state.nativeResult?.result.raw).toContain('API gateway');
  });

  it('runs audio translation inline and stores the translation output in unified state', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      expect(String(input)).toBe('/v1/audio/translations');
      expect(init?.method).toBe('POST');
      expect(new Headers(init?.headers).get('Authorization')).toBe('Bearer olp_audio_key');
      expect(init?.body).toBeInstanceOf(FormData);
      return new Response('{"text":"Hello world"}', { status: 200 });
    });
    vi.stubGlobal('fetch', fetchMock);

    const state = playground();
    state.model = 'whisper-route';
    state.composer = 'advanced';
    state.operation = 'translation';
    expect(state.plan.kind).toBe('audio');
    expect(state.plan.submissionError).toBe('Enter an inference API key for this route.');

    state.publicApiKey = 'olp_audio_key';
    expect(state.plan.submissionError).toBe('Choose an audio file to translate.');

    const file = new File(['audio-bytes'], 'clip.wav', { type: 'audio/wav' });
    state.audioFiles = [file] as unknown as FileList;
    expect(state.plan.submissionError).toBeNull();

    await state.submit(submitEvent());

    expect(fetchMock).toHaveBeenCalledOnce();
    expect(state.publicMode).toBe('audio');
    expect(state.audioResult).toEqual({ route: 'whisper-route', format: 'json', text: '{"text":"Hello world"}' });
  });

  it('keeps multi-turn history and sends system, messages, and top_p on follow-up turns', async () => {
    const requests: Array<Record<string, unknown>> = [];
    serve(async (request: Request) => {
      route(request, 'POST', '/api/v1/playground');
      const body = (await request.json()) as Record<string, unknown>;
      requests.push(body);
      const reply = requests.length === 1 ? 'First reply' : 'Second reply';
      return json(
        playgroundResponse(reply, { ttft_ms: 140, latency_ms: 620, estimated_cost: '0.0004', currency: 'USD' })
      );
    });

    const state = playground();
    state.model = 'support-chat';
    state.systemPrompt = 'You are concise.';
    state.topP = '0.85';
    state.input = 'First turn';

    await state.submit(submitEvent());
    expect(state.messages).toEqual([
      { role: 'user', content: 'First turn' },
      { role: 'assistant', content: 'First reply' }
    ]);
    expect(state.input).toBe('');

    state.input = 'Follow-up turn';
    await state.submit(submitEvent());

    expect(requests).toHaveLength(2);
    expect(requests[1]).toMatchObject({
      model: 'support-chat',
      system: 'You are concise.',
      top_p: 0.85,
      messages: [
        { role: 'user', content: 'First turn' },
        { role: 'assistant', content: 'First reply' },
        { role: 'user', content: 'Follow-up turn' }
      ]
    });
    expect(requests[1]).not.toHaveProperty('input');
    expect(state.messages).toHaveLength(4);
  });

  it('saves the completed user turn and variables, even after the draft changes', async () => {
    const saved: Array<Record<string, unknown>> = [];
    serve(
      async (req) => {
        const path = new URL(req.url).pathname;
        if (path === '/api/v1/playground') return json(playgroundResponse('Hello back'));
        if (path === '/api/v1/evals/datasets')
          return json({ items: [{ id: 'dataset', name: 'Cases', item_count: 0 }] });
        if (path === '/api/v1/evals/datasets/dataset/items') {
          saved.push((await req.json()) as Record<string, unknown>);
          return json({}, 201);
        }
        return json({ items: [] });
      },
      ['read', 'playground', 'configure']
    );
    const state = playground();
    const { target } = mountWithState(PlaygroundResult, { playground: state });
    state.model = 'support-chat';
    state.promptLibrary.setVariableValue('name', 'Ana');
    for (const input of ['Hello {{name}}', 'Follow up']) {
      state.input = input;
      await state.submit(submitEvent());
      state.model = 'next-route';
      state.input = 'Unsent draft';
      state.promptLibrary.setVariableValue('name', 'New draft');
      await eventually(() => expect(target.querySelector('[data-testid="save-to-dataset-btn"]')).not.toBeNull());
      clickButton(target, 'Save to dataset');
      await eventually(() => expect(findControl(target, 'Target dataset', HTMLSelectElement).value).toBe('dataset'));
      clickButton(target, 'Save test case');
      await eventually(() => expect(target.querySelector('[data-testid="save-to-dataset-panel"]')).toBeNull());
      state.model = 'support-chat';
      state.promptLibrary.setVariableValue('name', 'Ana');
    }
    expect(saved).toEqual(
      ['Hello Ana', 'Follow up'].map((input) => ({
        input,
        variables: { name: 'Ana' },
        expected_output: 'Hello back',
        metadata: { source: 'playground', route: 'support-chat' }
      }))
    );
  });

  it('uses the selected compare surface even when the hidden single operation requires OpenAI', async () => {
    const surfaces: string[] = [];
    serve(async (request) => {
      surfaces.push((await request.json()).surface);
      return json(playgroundResponse('Reply'));
    });
    const state = playground();
    state.composer = 'advanced';
    state.operation = 'embeddings';
    state.setViewMode('compare');
    state.surface = 'gemini';
    state.compare.streamEnabled = false;
    state.compare.lanes[0]!.model = 'generation';
    state.compare.followUpInput = 'Hello';
    flushSync();

    await state.compare.submit(submitEvent());

    expect(surfaces).toEqual(['gemini']);
    state.setViewMode('single');
    flushSync();
    expect(state.surface).toBe('openai');
  });

  it('only ranks estimated costs when priced lanes share a currency', async () => {
    let currency = 'EUR';
    serve(async (request) => {
      const { model } = await request.json();
      const estimate =
        model === 'first' ? { estimated_cost: '0.15', currency: 'USD' } : { estimated_cost: '0.12', currency };
      return json(playgroundResponse('Reply', estimate));
    });
    const state = playground();
    state.setViewMode('compare');
    state.compare.streamEnabled = false;
    state.compare.lanes[0]!.model = 'first';
    state.compare.lanes[1]!.model = 'second';
    state.compare.followUpInput = 'Hello';
    await state.compare.submit(submitEvent());
    expect(state.compare.bestCost).toBeNull();

    currency = 'USD';
    state.compare.followUpInput = 'Again';
    await state.compare.submit(submitEvent());
    expect(state.compare.bestCost).toBe(0.12);
  });

  it('executes up to 3 routes concurrently in Compare mode and isolates lane errors', async () => {
    serve(async (request: Request) => {
      route(request, 'POST', '/api/v1/playground');
      const body = (await request.json()) as { model: string; messages: Array<{ role: string; content: string }> };
      if (body.model === 'broken-route') {
        return json({ title: 'Upstream timeout', status: 502 }, 502);
      }
      if (body.model === 'unpriced-route') {
        return json(
          playgroundResponse(`Reply from ${body.model}`, {
            ttft_ms: 115,
            latency_ms: 680,
            provider_model: 'claude-3-5-haiku',
            estimated_cost: null,
            usage: { input_tokens: 100, output_tokens: 80, total_tokens: 180 }
          })
        );
      }
      return json(
        playgroundResponse(`Reply from ${body.model}`, {
          ttft_ms: 180,
          latency_ms: 1120,
          provider_model: 'gpt-4.1-mini',
          estimated_cost: '0.0004',
          currency: 'USD',
          usage: { input_tokens: 120, output_tokens: 90, total_tokens: 210 }
        })
      );
    });

    const state = playground();
    state.setViewMode('compare');
    state.systemPrompt = 'Be concise.';
    state.topP = '0.9';
    state.compare.streamEnabled = false;
    state.compare.lanes[0]!.model = 'support-chat';
    state.compare.lanes[1]!.model = 'unpriced-route';
    state.compare.addLane('broken-route');
    expect(state.compare.lanes).toHaveLength(3);
    expect(state.compare.canAddLane).toBe(false);

    state.compare.followUpInput = 'Diagnose HTTP 429';
    await state.compare.submit(submitEvent());

    expect(state.compare.lanes[0]!.messages).toEqual([
      { role: 'user', content: 'Diagnose HTTP 429' },
      { role: 'assistant', content: 'Reply from support-chat' }
    ]);
    expect(state.compare.lanes[0]!.estimatedCost).toBe('0.0004');
    expect(state.compare.lanes[0]!.ttftMs).toBe(180);

    expect(state.compare.lanes[1]!.messages).toEqual([
      { role: 'user', content: 'Diagnose HTTP 429' },
      { role: 'assistant', content: 'Reply from unpriced-route' }
    ]);
    expect(state.compare.lanes[1]!.estimatedCost).toBeNull();
    expect(state.compare.bestTtft).toBe(115);

    expect(state.compare.lanes[2]!.error).toBeTruthy();
    expect(state.compare.lanes[2]!.messages).toEqual([]);
    expect(state.compare.lanes[2]!.failedPrompt).toBe('Diagnose HTTP 429');
  });

  it('aborts an in-flight unary request on cancel, rolls back the turn, restores input, and shows no error banner', async () => {
    let requestSignal: AbortSignal | undefined;
    serve((request: Request) => {
      route(request, 'POST', '/api/v1/playground');
      requestSignal = request.signal;
      return new Promise<Response>((_, reject) => {
        request.signal.addEventListener('abort', () => {
          reject(new DOMException('Aborted', 'AbortError'));
        });
      });
    });

    let state!: PlaygroundState;
    const mounted = mountState(({ target }) => {
      state = new PlaygroundState('support-chat');
      const context = getAllContexts();
      return mount(PlaygroundResult, { target, context, props: { playground: state } });
    });
    onTestFinished(() => unmount(mounted.value));

    state.messages = [
      { role: 'user', content: 'Earlier question' },
      { role: 'assistant', content: 'Earlier reply' }
    ];
    state.input = 'Slow follow-up';

    const pending = state.submit(submitEvent());
    await eventually(() => expect(state.running).toBe(true));
    expect(state.canCancel).toBe(true);
    expect(state.input).toBe('');
    expect(state.messages).toHaveLength(3);

    state.cancel();
    await pending;
    flushSync();

    expect(requestSignal?.aborted).toBe(true);
    await eventually(() => expect(state.running).toBe(false));
    flushSync();
    expect(state.mutation.isError).toBe(false);
    expect(mounted.target.querySelector('.callout.danger')).toBeNull();
    expect(state.messages).toEqual([
      { role: 'user', content: 'Earlier question' },
      { role: 'assistant', content: 'Earlier reply' }
    ]);
    expect(state.input).toBe('Slow follow-up');
  });

  it('rolls back single-pane user turns on failure and restores input only when empty', async () => {
    let resolvePending!: (response: Response) => void;
    serve((request: Request) => {
      route(request, 'POST', '/api/v1/playground');
      return new Promise<Response>((resolve) => {
        resolvePending = resolve;
      });
    });

    const state = playground();
    state.model = 'support-chat';
    state.input = 'First attempt';

    const first = state.submit(submitEvent());
    await eventually(() => expect(state.running).toBe(true));
    resolvePending(json({ title: 'Upstream failure', status: 502 }, 502));
    await first;

    expect(state.messages).toEqual([]);
    expect(state.input).toBe('First attempt');
    await eventually(() => expect(state.mutation.isError).toBe(true));

    const second = state.submit(submitEvent());
    await eventually(() => expect(state.running).toBe(true));
    state.input = 'Draft typed while running';
    resolvePending(json({ title: 'Upstream failure', status: 502 }, 502));
    await second;

    expect(state.messages).toEqual([]);
    expect(state.input).toBe('Draft typed while running');
  });

  it('removes only the failed turn while keeping edits made during the request', async () => {
    const pending = Promise.withResolvers<Response>();
    serve(() => pending.promise);
    const state = playground();
    state.model = 'support-chat';
    state.appendMessage('user', 'Original question');
    state.input = 'Follow-up';
    const submission = state.submit(submitEvent());
    await eventually(() => expect(state.running).toBe(true));
    state.updateMessage(0, { content: 'Corrected question' });
    pending.resolve(json({ title: 'Upstream failure', status: 502 }, 502));
    await submission;

    expect(state.messages).toEqual([{ role: 'user', content: 'Corrected question' }]);
    expect(state.input).toBe('Follow-up');
  });

  it('ignores public responses that finish after cancellation', async () => {
    const pending = Promise.withResolvers<Response>();
    serve(() => pending.promise);
    const state = playground();
    state.model = 'search-route';
    state.composer = 'advanced';
    state.applyTemplate('tavily-search');
    state.publicApiKey = 'olp_native_key';

    const submission = state.submit(submitEvent());
    await eventually(() => expect(state.publicBusy).toBe('native'));
    state.cancel();
    pending.resolve(json({ results: [] }));
    await submission;

    expect(state.running).toBe(false);
    expect(state.nativeResult).toBeNull();
    expect(state.publicError).toBeNull();
  });

  it('ignores frames and done events after a compare lane is canceled', async () => {
    vi.stubGlobal('ReadableStream', new Response('').body!.constructor);
    let stream!: ReadableStreamDefaultController<Uint8Array>;
    const encoder = new TextEncoder();
    serve(
      () =>
        new Response(
          new ReadableStream({
            start(controller) {
              stream = controller;
              stream.enqueue(encoder.encode('event: frame\ndata: {"data":"first"}\n\n'));
            }
          }),
          { headers: { 'Content-Type': 'text/event-stream' } }
        )
    );
    const state = playground();
    state.setViewMode('compare');
    const lane = state.compare.lanes[0]!;
    lane.model = 'support-chat';
    state.compare.followUpInput = 'Hello';
    const submission = state.compare.submit(submitEvent());
    await eventually(() => expect([lane.error, lane.execution.streamText]).toEqual([null, 'first']));
    lane.cancel();
    stream.enqueue(encoder.encode('event: frame\ndata: {"data":"late"}\n\nevent: done\ndata: {"latency_ms":30}\n\n'));
    stream.close();
    await submission;

    expect(lane.running).toBe(false);
    expect(lane.execution.streamText).toBe('first');
    expect(lane.hasMetrics).toBe(false);
    expect(isFirstRequestVerified()).toBe(false);
    expect(state.compare.followUpInput).toBe('Hello');
  });

  it('discards stale unary responses that resolve after clearResult and compare.clearAll', async () => {
    const resolvers: Array<(response: Response) => void> = [];
    serve((request: Request) => {
      route(request, 'POST', '/api/v1/playground');
      return new Promise<Response>((resolve) => {
        resolvers.push(resolve);
      });
    });

    const state = playground();
    state.model = 'support-chat';
    state.input = 'Stale single-pane prompt';

    const singlePending = state.submit(submitEvent());
    await eventually(() => expect(resolvers).toHaveLength(1));
    state.clearResult();
    resolvers[0]!(json(playgroundResponse('Late single reply')));
    await singlePending;

    expect(state.mutation.data).toBeUndefined();
    expect(state.messages).toEqual([]);
    expect(state.input).toBe('');

    state.setViewMode('compare');
    state.compare.streamEnabled = false;
    state.compare.lanes[0]!.model = 'route-a';
    state.compare.lanes[1]!.model = 'route-b';
    state.compare.followUpInput = 'Stale compare prompt';

    const comparePending = state.compare.submit(submitEvent());
    await eventually(() => expect(resolvers).toHaveLength(3));
    state.compare.clearAll();
    resolvers[1]!(json(playgroundResponse('Late lane A reply')));
    resolvers[2]!(json(playgroundResponse('Late lane B reply')));
    await comparePending;

    for (const lane of state.compare.lanes) {
      expect(lane.execution.lastResponse).toBeNull();
      expect(lane.execution.mutation.data).toBeUndefined();
      expect(lane.messages).toEqual([]);
      expect(lane.error).toBeNull();
    }
    expect(state.compare.followUpInput).toBe('');
  });

  it('disables compare Clear while running and aborts unary compare lanes on Cancel all without errors', async () => {
    const signals: AbortSignal[] = [];
    serve((request: Request) => {
      route(request, 'POST', '/api/v1/playground');
      signals.push(request.signal);
      return new Promise<Response>((_, reject) => {
        request.signal.addEventListener('abort', () => {
          reject(new DOMException('Aborted', 'AbortError'));
        });
      });
    });

    const target = mountInHarness([PlaygroundPage], { attachToBody: true });
    findControl(target, 'Compare').click();
    flushSync();

    const streamToggle = findControl(target, 'Stream the response', HTMLInputElement);
    streamToggle.click();
    flushSync();

    setFieldValue(target.querySelector<HTMLInputElement>('input[aria-label="Lane 1 route slug"]')!, 'route-a');
    setFieldValue(target.querySelector<HTMLInputElement>('input[aria-label="Lane 2 route slug"]')!, 'route-b');
    const followUp = target.querySelector<HTMLTextAreaElement>('textarea[aria-label="Comparison prompt"]')!;
    setFieldValue(followUp, 'Compare unary abort');

    clickButton(target, 'Run test');
    await eventually(() => expect(signals).toHaveLength(2));
    flushSync();

    const clearButton = Array.from(target.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Clear');
    expect(clearButton?.disabled).toBe(true);

    const laneCancelButtons = Array.from(target.querySelectorAll('button')).filter(
      (b) => b.textContent?.trim() === 'Cancel'
    );
    expect(laneCancelButtons).toHaveLength(2);

    clickButton(target, 'Cancel all');
    await eventually(() => expect(clearButton?.disabled).toBe(false));
    flushSync();

    expect(signals.every((signal) => signal.aborted)).toBe(true);
    expect(target.querySelectorAll('.callout.danger')).toHaveLength(0);
    expect(followUp.value).toBe('Compare unary abort');
    expect(target.querySelectorAll('.user-bubble')).toHaveLength(0);
  });

  it('retries only the failed compare lane inline and restores followUpInput on total failure', async () => {
    let brokenAttempts = 0;
    const requestedModels: string[] = [];
    serve(async (request: Request) => {
      route(request, 'POST', '/api/v1/playground');
      const body = (await request.json()) as { model: string };
      requestedModels.push(body.model);
      if (body.model === 'broken-route') {
        brokenAttempts += 1;
        if (brokenAttempts === 1) {
          return json({ title: 'Temporary upstream error', status: 502 }, 502);
        }
      }
      if (body.model === 'always-fails') {
        return json({ title: 'Permanent upstream error', status: 502 }, 502);
      }
      return json(playgroundResponse(`Reply from ${body.model}`));
    });

    let state!: PlaygroundState;
    const mounted = mountState(({ target }) => {
      state = new PlaygroundState();
      state.setViewMode('compare');
      state.compare.streamEnabled = false;
      state.compare.lanes[0]!.model = 'healthy-route';
      state.compare.lanes[1]!.model = 'broken-route';
      const context = getAllContexts();
      return mount(PlaygroundCompareView, { target, context, props: { playground: state } });
    });
    onTestFinished(() => unmount(mounted.value));

    state.compare.followUpInput = 'Explain rate limits';
    await state.compare.submit(submitEvent());
    flushSync();

    expect(state.compare.lanes[0]!.messages).toEqual([
      { role: 'user', content: 'Explain rate limits' },
      { role: 'assistant', content: 'Reply from healthy-route' }
    ]);
    expect(state.compare.lanes[1]!.messages).toEqual([]);
    expect(state.compare.lanes[1]!.failedPrompt).toBe('Explain rate limits');
    expect(state.compare.followUpInput).toBe('');

    const lane2 = mounted.target.querySelector<HTMLElement>('[data-testid="compare-lane-1"]')!;
    const retryButton = Array.from(lane2.querySelectorAll('button')).find((b) => visibleLabel(b) === 'Retry');
    expect(retryButton).toBeTruthy();

    requestedModels.length = 0;
    retryButton!.click();
    await eventually(() => expect(state.compare.lanes[1]!.messages).toHaveLength(2));
    flushSync();

    expect(requestedModels).toEqual(['broken-route']);
    expect(state.compare.lanes[1]!.messages).toEqual([
      { role: 'user', content: 'Explain rate limits' },
      { role: 'assistant', content: 'Reply from broken-route' }
    ]);
    expect(state.compare.lanes[1]!.failedPrompt).toBeNull();
    expect(state.compare.lanes[1]!.error).toBeNull();

    state.compare.lanes[0]!.model = 'always-fails';
    state.compare.lanes[1]!.model = 'always-fails';
    state.compare.followUpInput = 'All lanes fail';
    await state.compare.submit(submitEvent());
    expect(state.compare.followUpInput).toBe('All lanes fail');
  });

  it('shows route loading, error with Retry routes, empty state, and manual slug entry in PlaygroundCompareView', async () => {
    let resolveRoutes!: (routes: Awaited<ReturnType<typeof listRoutes>>) => void;
    let rejectRoutes!: (error: Error) => void;
    vi.mocked(listRoutes).mockImplementationOnce(
      () =>
        new Promise((resolve, reject) => {
          resolveRoutes = resolve;
          rejectRoutes = reject;
        })
    );
    serve(() => json({}));

    let state!: PlaygroundState;
    const mounted = mountState(({ target }) => {
      state = new PlaygroundState();
      state.setViewMode('compare');
      const context = getAllContexts();
      return mount(PlaygroundCompareView, { target, context, props: { playground: state } });
    });
    onTestFinished(() => unmount(mounted.value));
    flushSync();

    expect(mounted.target.textContent).toContain('Loading active routes…');

    rejectRoutes(new Error('Control API unreachable'));
    await eventually(() => expect(mounted.target.textContent).toContain('Control API unreachable'));
    flushSync();

    expect(mounted.target.textContent).toContain('You can still enter a route slug.');
    const lane1Input = mounted.target.querySelector<HTMLInputElement>('input[aria-label="Lane 1 route slug"]')!;
    expect(lane1Input.disabled).toBe(false);
    setFieldValue(lane1Input, 'manual-route');
    expect(state.compare.lanes[0]!.model).toBe('manual-route');

    vi.mocked(listRoutes).mockResolvedValueOnce([]);
    clickButton(mounted.target, 'Retry routes');
    await eventually(() =>
      expect(mounted.target.textContent).toContain('No active routes are available. Activate a route to get started.')
    );

    vi.mocked(listRoutes).mockResolvedValueOnce([strictRouteFixture('active-route')]);
    await state.routes.refetch();
    flushSync();
    const options = Array.from(mounted.target.querySelectorAll('#compare-routes-list option')).map((opt) =>
      opt.getAttribute('value')
    );
    expect(options).toEqual(['active-route']);
    void resolveRoutes;
  });

  it('prefills the route slug from initialRoute for both known and unknown routes', () => {
    serve(() => json({}));
    const known = mountState(() => new PlaygroundState(' gpt-4o-prod ')).value;
    expect(known.model).toBe('gpt-4o-prod');

    const unknown = mountState(() => new PlaygroundState('missing-route')).value;
    expect(unknown.model).toBe('missing-route');
    expect(unknown.selectedRoute).toBeUndefined();

    const mounted = mountState(
      ({ target }) => {
        const context = getAllContexts();
        return mount(PlaygroundPage, { target, context, props: { initialRoute: 'claude-sonnet-support' } });
      },
      { attach: true }
    );
    onTestFinished(() => unmount(mounted.value));
    flushSync();
    const input = findControl(mounted.target, 'Route slug', HTMLInputElement);
    expect(input.value).toBe('claude-sonnet-support');
  });

  it('links operation mismatch and validation errors to failing controls in PlaygroundComposer', async () => {
    vi.mocked(listRoutes).mockResolvedValue([
      {
        id: 'route-1',
        slug: 'chat-only',
        state: 'active',
        latest_revision: { operations: ['generation'], fidelity: { mode: 'standard' } }
      } as never
    ]);
    serve(() => json({}));

    let state!: PlaygroundState;
    const mounted = mountState(({ target }) => {
      state = new PlaygroundState('chat-only');
      const context = getAllContexts();
      return mount(PlaygroundComposer, { target, context, props: { playground: state } });
    });
    onTestFinished(() => unmount(mounted.value));

    await eventually(() => expect(state.selectedRoute?.slug).toBe('chat-only'));
    state.composer = 'advanced';
    state.operation = 'embeddings';
    flushSync();

    const operationSelect = findControl(mounted.target, 'Operation', HTMLSelectElement);
    expect(operationSelect.getAttribute('aria-invalid')).toBe('true');
    const opErrorId = operationSelect.getAttribute('aria-describedby')?.split(' ').find(Boolean);
    expect(opErrorId).toBeTruthy();
    const opAlert = opErrorId ? mounted.target.querySelector<HTMLElement>(`#${CSS.escape(opErrorId)}`) : null;
    expect(opAlert?.getAttribute('role')).toBe('alert');
    expect(opAlert?.textContent).toContain('does not offer this operation');

    state.composer = 'basic';
    state.model = '';
    flushSync();
    await state.submit(submitEvent());
    flushSync();

    const modelInput = findControl(mounted.target, 'Route slug', HTMLInputElement);
    expect(modelInput.getAttribute('aria-invalid')).toBe('true');
    const modelErrorIds = modelInput.getAttribute('aria-describedby')?.split(' ').filter(Boolean) ?? [];
    const modelAlert = modelErrorIds
      .map((id) => mounted.target.querySelector<HTMLElement>(`#${CSS.escape(id)}`))
      .find((el) => el?.getAttribute('role') === 'alert');
    expect(modelAlert?.textContent).toContain('Enter an active route slug.');

    state.model = 'chat-only';
    state.input = '';
    flushSync();
    await state.submit(submitEvent());
    flushSync();

    const promptField = findControl(mounted.target, 'Prompt', HTMLTextAreaElement);
    expect(promptField.getAttribute('aria-invalid')).toBe('true');
    const promptErrorIds = promptField.getAttribute('aria-describedby')?.split(' ').filter(Boolean) ?? [];
    const promptAlert = promptErrorIds
      .map((id) => mounted.target.querySelector<HTMLElement>(`#${CSS.escape(id)}`))
      .find((el) => el?.getAttribute('role') === 'alert');
    expect(promptAlert?.textContent).toContain('Enter a prompt.');
  });

  it('links RealtimeTrace parse errors directly to the Native event JSON textarea without duplicate alerts', () => {
    const { target } = mountWithState(RealtimeTrace);
    const textarea = findControl(target, 'Native event JSON', HTMLTextAreaElement);
    setFieldValue(textarea, '{not json');
    clickButton(target, 'Inspect event order locally');

    expect(textarea.getAttribute('aria-invalid')).toBe('true');
    const errorId = textarea.getAttribute('aria-describedby')?.split(' ').find(Boolean);
    expect(errorId).toBeTruthy();
    const alert = errorId ? target.querySelector<HTMLElement>(`#${CSS.escape(errorId)}`) : null;
    expect(alert?.getAttribute('role')).toBe('alert');
    expect(alert?.textContent?.trim()).toBeTruthy();
    expect(target.querySelectorAll('[role="alert"]')).toHaveLength(1);
  });

  it('orders the active route first without duplicates when switching to Compare mode', async () => {
    expect(orderCompareRouteSlugs(['route-a', 'route-b', 'route-c', 'route-d'], 'route-c')).toEqual([
      'route-c',
      'route-a',
      'route-b',
      'route-d'
    ]);

    const activeRoutes = ['route-a', 'route-b', 'route-c', 'route-d'].map((slug, index) => ({
      id: `route-${index + 1}`,
      slug,
      state: 'active'
    })) as unknown as Awaited<ReturnType<typeof listRoutes>>;

    vi.mocked(listRoutes).mockResolvedValue(activeRoutes);
    serve(() => json({}));

    // Case 1: routes already loaded when switching from Single to Compare
    const preloaded = playground();
    await eventually(() => expect(preloaded.routes.data).toHaveLength(4));
    preloaded.model = 'route-d';
    preloaded.setViewMode('compare');
    expect(preloaded.compare.lanes.map((lane) => lane.model)).toEqual(['route-d', 'route-a', 'route-b']);

    // Idempotent once lanes are populated / edited by the user
    preloaded.compare.lanes[0]!.model = 'custom-route';
    preloaded.setViewMode('single');
    preloaded.setViewMode('compare');
    expect(preloaded.compare.lanes[0]!.model).toBe('custom-route');

    // Case 2: routes load asynchronously after Compare mode is active
    let resolveRoutes!: (routes: Awaited<ReturnType<typeof listRoutes>>) => void;
    vi.mocked(listRoutes).mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveRoutes = resolve;
        })
    );
    const asyncState = playground();
    asyncState.model = 'route-c';
    asyncState.setViewMode('compare');
    flushSync();
    expect(asyncState.compare.lanes.every((lane) => lane.model === '')).toBe(true);

    resolveRoutes(activeRoutes);
    await eventually(() =>
      expect(asyncState.compare.lanes.map((lane) => lane.model)).toEqual(['route-c', 'route-a', 'route-b'])
    );
    for (const lane of asyncState.compare.lanes) lane.model = '';
    flushSync();
    expect(asyncState.compare.lanes.every((lane) => lane.model === '')).toBe(true);

    vi.mocked(listRoutes).mockResolvedValueOnce(activeRoutes.slice(0, 1));
    const oneRoute = playground();
    await eventually(() => expect(oneRoute.routes.data).toHaveLength(1));
    oneRoute.setViewMode('compare');
    expect(oneRoute.compare.lanes.map((lane) => lane.model)).toEqual(['route-a', '']);
  });

  it('renders a multiline textarea in Compare mode with turn-aware copy and Cmd/Ctrl+Enter submission', async () => {
    const requests: Array<{ model: string; messages: Array<{ role: string; content: string }> }> = [];
    serve(async (request: Request) => {
      route(request, 'POST', '/api/v1/playground');
      const body = (await request.json()) as { model: string; messages: Array<{ role: string; content: string }> };
      requests.push(body);
      return json(playgroundResponse(`Reply from ${body.model}`));
    });

    let state!: PlaygroundState;
    const mounted = mountState(
      ({ target }) => {
        state = new PlaygroundState();
        state.viewMode = 'compare';
        state.compare.streamEnabled = false;
        state.compare.lanes[0]!.model = 'route-a';
        state.compare.lanes[1]!.model = 'route-b';
        const context = getAllContexts();
        return mount(PlaygroundCompareView, { target, context, props: { playground: state } });
      },
      { attach: true }
    );
    onTestFinished(() => unmount(mounted.value));
    flushSync();

    const textarea = mounted.target.querySelector<HTMLTextAreaElement>('textarea.followup-input');
    expect(textarea).not.toBeNull();
    expect(textarea?.getAttribute('aria-label')).toBe('Comparison prompt');
    expect(textarea?.getAttribute('placeholder')).toBe('Send a prompt to all 2 routes…');

    setFieldValue(textarea!, 'Line one\nLine two');
    // Plain Enter does not submit
    textarea!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
    expect(requests).toHaveLength(0);

    // Ctrl+Enter submits
    textarea!.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'Enter', ctrlKey: true, bubbles: true, cancelable: true })
    );
    await eventually(() => expect(requests).toHaveLength(2));
    expect(requests[0]?.messages[0]?.content).toBe('Line one\nLine two');

    flushSync();
    expect(textarea?.getAttribute('aria-label')).toBe('Follow-up message');
    expect(textarea?.getAttribute('placeholder')).toBe('Send a follow-up message to all 2 routes…');
  });

  it('exports a repeated follow-up prompt in both single and compare modes', () => {
    serve(() => json({}));
    let state!: PlaygroundState;
    const mounted = mountState(
      ({ target }) => {
        state = new PlaygroundState('support-chat');
        state.appendMessage('assistant', 'Echo');
        state.input = 'Echo';
        return mount(PlaygroundExportDialog, {
          target,
          context: getAllContexts(),
          props: { playground: state, onClose: vi.fn() }
        });
      },
      { attach: true }
    );
    onTestFinished(() => unmount(mounted.value));
    const snippet = () => mounted.target.querySelector('[data-testid="export-code-snippet"]')?.textContent;
    flushSync();
    expect(snippet()?.match(/"Echo"/g)).toHaveLength(2);

    state.setViewMode('compare');
    state.compare.lanes[0]!.model = 'compare-route';
    state.compare.lanes[0]!.messages = [{ role: 'assistant', content: 'Repeat' }];
    state.compare.followUpInput = 'Repeat';
    flushSync();
    expect(snippet()?.match(/"Repeat"/g)).toHaveLength(2);
  });

  it('passes tools, routing, and advanced payloads into PlaygroundExportDialog and warns on invalid JSON', () => {
    serve(() => json({}));
    let state!: PlaygroundState;
    const mounted = mountState(
      ({ target }) => {
        state = new PlaygroundState('support-chat');
        state.mode = 'tools';
        state.input = 'Weather in Paris?';
        state.routing = '{"strategy":"price","allow_fallbacks":false}';
        state.publicApiKey = 'olp_secret_must_never_export';
        const context = getAllContexts();
        return mount(PlaygroundExportDialog, { target, context, props: { playground: state, onClose: vi.fn() } });
      },
      { attach: true }
    );
    onTestFinished(() => unmount(mounted.value));
    flushSync();

    const snippetEl = () => mounted.target.querySelector('[data-testid="export-code-snippet"]')?.textContent ?? '';
    expect(snippetEl()).toContain('"get_weather"');
    expect(snippetEl()).toContain('X-OLP-Routing:');
    expect(snippetEl()).toContain('"strategy":"price"');
    expect(snippetEl()).not.toContain('olp_secret_must_never_export');
    expect(mounted.target.querySelector('[data-testid="export-validation-warnings"]')).toBeNull();

    // Invalid tools JSON surfaces inline warning
    state.toolsJson = '{not json';
    flushSync();
    const warningText = mounted.target.querySelector('[data-testid="export-validation-warnings"]')?.textContent ?? '';
    expect(warningText).toContain('Tools JSON');

    // Advanced OCR operation targets /v1/ocr
    state.composer = 'advanced';
    state.applyTemplate('mistral-ocr');
    flushSync();
    expect(snippetEl()).toContain('/v1/ocr');
    expect(snippetEl()).toContain('"model": "support-chat"');
    expect(mounted.target.querySelector('[data-testid="export-validation-warnings"]')).toBeNull();
  });

  it('submits image-only prompts, preserves attachments across turns, and restores them on failed submit', async () => {
    const samplePNG =
      'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=';
    let shouldFail = true;
    const bodies: unknown[] = [];

    serve(async (req) => {
      route(req, 'POST', '/api/v1/playground');
      bodies.push(await req.json());
      if (shouldFail) {
        return json({ error: { code: 'upstream_error', message: 'Upstream failed' } }, 502);
      }
      return json(playgroundResponse('I see a 1x1 pixel.'));
    });

    const state = playground();
    state.model = 'vision-route';
    state.input = '';
    expect(state.addInputAttachments([{ url: samplePNG, mime_type: 'image/png', filename: 'pixel.png' }])).toBe(true);

    // Failed submit rolls back both message and inputAttachments
    await state.submit(submitEvent());
    expect(state.messages).toHaveLength(0);
    expect(state.inputAttachments).toHaveLength(1);
    expect(state.inputAttachments[0]?.filename).toBe('pixel.png');
    expect(bodies[0]).toMatchObject({
      model: 'vision-route',
      input: '',
      attachments: [{ url: samplePNG, mime_type: 'image/png', filename: 'pixel.png' }]
    });

    // Successful submit keeps image turn in thread and appends assistant reply
    shouldFail = false;
    await state.submit(submitEvent());
    expect(state.inputAttachments).toHaveLength(0);
    expect(state.messages).toEqual([
      { role: 'user', content: '', attachments: [{ url: samplePNG, mime_type: 'image/png', filename: 'pixel.png' }] },
      { role: 'assistant', content: 'I see a 1x1 pixel.' }
    ]);
  });

  it('recognizes a literal wildcard route, seeds target suffix suggestions, expands to a concrete slug, and blocks unexpanded submission', async () => {
    const wildcardRoute = {
      id: 'route-wild-1',
      slug: 'team/chat/*',
      state: 'active',
      latest_revision: {
        id: 'rev-wild-1',
        revision: 1,
        fidelity: { mode: 'transformed' },
        operations: ['generation'],
        targets: [
          { provider_model: 'gpt-4o', available: true },
          { provider_model: 'gpt-4o-mini', available: true },
          { provider_model: '*', available: true }
        ]
      }
    } as unknown as Awaited<ReturnType<typeof listRoutes>>[number];
    const exactRoute = {
      ...strictRouteFixture('support-chat'),
      latest_revision: { id: 'rev-2', revision: 1, fidelity: { mode: 'transformed' }, operations: ['generation'] }
    } as unknown as Awaited<ReturnType<typeof listRoutes>>[number];
    vi.mocked(listRoutes).mockResolvedValue([wildcardRoute, exactRoute]);

    const handler = vi.fn(async (req: Request) => {
      route(req, 'POST', '/api/v1/playground');
      expect(await req.json()).toMatchObject({ model: 'team/chat/gpt-4o', input: 'Hello' });
      return json(playgroundResponse('Expanded reply'));
    });
    serve(handler);

    const state = mountState(() => new PlaygroundState('team/chat/*')).value;
    await eventually(() => expect(state.wildcardRoute?.slug).toBe('team/chat/*'));

    expect(state.selectedRoute).toBeUndefined();
    expect(state.wildcardPrefix).toBe('team/chat/');
    expect(state.wildcardSuffix).toBe('');
    expect(state.wildcardSuffixSuggestions).toEqual(['gpt-4o', 'gpt-4o-mini']);

    // Submitting with empty suffix blocks request and points validation to wildcardSuffix
    state.input = 'Hello';
    await state.submit(submitEvent());
    expect(state.validationField).toBe('wildcardSuffix');
    expect(state.validationError).toContain('team/chat/*');
    expect(handler).not.toHaveBeenCalled();

    // Typing an invalid suffix stays bound to the wildcard route and blocks submission
    state.setWildcardSuffix('../bad');
    expect(state.wildcardRoute?.slug).toBe('team/chat/*');
    expect(state.selectedRoute).toBeUndefined();
    await state.submit(submitEvent());
    expect(state.validationField).toBe('wildcardSuffix');
    expect(handler).not.toHaveBeenCalled();

    // Selecting a concrete suffix resolves selectedRoute, feeds Compare mode, and runs immediately
    state.setWildcardSuffix('gpt-4o');
    expect(state.model).toBe('team/chat/gpt-4o');
    expect(state.selectedRoute?.slug).toBe('team/chat/*');
    expect(state.validationError).toBe('');

    state.setViewMode('compare');
    expect(state.compare.lanes.map((lane) => lane.model)).toEqual(['team/chat/gpt-4o', 'support-chat']);
    state.setViewMode('single');

    await state.submit(submitEvent());
    expect(handler).toHaveBeenCalledOnce();
    expect(state.completedRequest?.model).toBe('team/chat/gpt-4o');
  });

  it('runs a standard multi-turn tool loop with tool_choice, mock tool results, and continuation', async () => {
    const requests: Array<Record<string, unknown>> = [];
    serve(async (req) => {
      route(req, 'POST', '/api/v1/playground');
      const body = (await req.json()) as Record<string, unknown>;
      requests.push(body);
      if (requests.length === 1) {
        return json({
          ...playgroundResponse(''),
          finish_reason: 'tool_calls',
          tool_calls: [{ id: 'call_weather_1', name: 'get_weather', arguments: '{"city":"Paris"}' }]
        });
      }
      return json(playgroundResponse('It is 22C and sunny in Paris.'));
    });

    const state = playground();
    state.model = 'support-chat';
    state.mode = 'tools';
    state.toolChoice = 'tool:get_weather';
    state.input = 'What is the weather in Paris?';

    await state.submit(submitEvent());

    expect(requests).toHaveLength(1);
    expect(requests[0]).toMatchObject({
      model: 'support-chat',
      tool_choice: { type: 'function', function: { name: 'get_weather' } }
    });
    expect(state.messages).toEqual([
      { role: 'user', content: 'What is the weather in Paris?' },
      {
        role: 'assistant',
        content: '',
        tool_calls: [{ id: 'call_weather_1', name: 'get_weather', arguments: '{"city":"Paris"}' }]
      }
    ]);
    expect(state.standardToolResults).toEqual(['']);

    state.standardToolResults[0] = '{"temp_c":22,"condition":"sunny"}';
    await state.continueToolCalls();

    expect(requests).toHaveLength(2);
    expect(requests[1]?.messages).toEqual([
      { role: 'user', content: 'What is the weather in Paris?' },
      {
        role: 'assistant',
        content: '',
        tool_calls: [{ id: 'call_weather_1', name: 'get_weather', arguments: '{"city":"Paris"}' }]
      },
      { role: 'tool', tool_call_id: 'call_weather_1', content: '{"temp_c":22,"condition":"sunny"}' }
    ]);
    await eventually(() => expect(state.mutation.data?.output_text).toBe('It is 22C and sunny in Paris.'));
    expect(state.messages.at(-1)).toEqual({ role: 'assistant', content: 'It is 22C and sunny in Paris.' });
    expect(state.standardToolResults).toEqual([]);
  });

  it('offers mock results for a streamed tool call and continues the tool loop', async () => {
    vi.mocked(listRoutes).mockResolvedValue([
      {
        id: 'route-1',
        slug: 'support-chat',
        state: 'active',
        latest_revision: { id: 'rev-1', revision: 1, fidelity: { mode: 'transformed' }, operations: ['generation'] }
      } as unknown as ActiveRoute
    ]);
    vi.mocked(simulateRouting).mockResolvedValue([{ attempt: {} }] as never);
    const toolCall = { id: 'call_weather_1', name: 'get_weather', arguments: '{"city":"Paris"}' };
    const requests: Array<Record<string, unknown>> = [];
    // jsdom has no ReadableStream; the stream client checks for the one fetch uses.
    vi.stubGlobal('ReadableStream', new Response('').body!.constructor);
    serve(async (req) => {
      if (req.method === 'GET') return json({ items: [], next_cursor: null });
      route(req, 'POST', '/api/v1/playground/stream');
      requests.push((await req.json()) as Record<string, unknown>);
      const done = { id: 'res-1', model: 'support-chat', ...(requests.length === 1 ? { tool_calls: [toolCall] } : {}) };
      return new Response(`event: done\ndata: ${JSON.stringify(done)}\n\n`, {
        headers: { 'Content-Type': 'text/event-stream' }
      });
    });

    const state = playground();
    state.model = 'support-chat';
    await eventually(() => expect(state.selectedRoute?.slug).toBe('support-chat'));
    state.toggleStream(true);
    await eventually(() => expect(state.streamCheck).toBe('ok'));
    state.mode = 'tools';
    state.input = 'What is the weather in Paris?';
    await state.submit(submitEvent());

    const { target } = mountWithState(PlaygroundResult, { playground: state }, { attach: true });
    setFieldValue(findControl(target, 'Mock result for call 1 (get_weather)', HTMLTextAreaElement), '{"temp_c":22}');
    clickButton(target, 'Submit tool results');

    await eventually(() => expect(requests).toHaveLength(2));
    expect(requests[1]?.messages).toEqual([
      { role: 'user', content: 'What is the weather in Paris?' },
      { role: 'assistant', content: '', tool_calls: [toolCall] },
      { role: 'tool', tool_call_id: 'call_weather_1', content: '{"temp_c":22}' }
    ]);
  });

  it('keeps server tool calls out of manual turns and scopes approval to the rerun', async () => {
    const requests: Array<Record<string, unknown>> = [];
    serve(async (req) => {
      if (req.method === 'GET') return json({ items: [] });
      route(req, 'POST', '/api/v1/playground');
      requests.push((await req.json()) as Record<string, unknown>);
      if (requests.length === 1) {
        return json(
          playgroundResponse('', {
            tool_calls: [{ id: 'call_1', name: 'close_ticket', arguments: '{}' }],
            tool_executions: [{ tool_call_id: 'call_1', tool_name: 'close_ticket', status: 'approval_required' }]
          })
        );
      }
      return json(playgroundResponse('Done'));
    });
    const state = playground();
    state.model = 'support-chat';
    state.mode = 'tools';
    state.toolChoice = 'tool:get_weather';
    state.toolSource = 'toolsets';
    state.selectedToolsetIds = ['11111111-1111-4111-8111-111111111111'];
    state.toolExecutionMode = 'live';
    state.input = 'Close ticket 123';

    await state.submit(submitEvent());
    expect(requests[0]).not.toHaveProperty('tool_choice');
    expect(state.messages).toEqual([{ role: 'user', content: 'Close ticket 123' }]);
    expect(state.standardToolResults).toEqual([]);

    await state.approveToolsAndRerun(['close_ticket']);
    expect(requests[1]).toEqual({ ...requests[0], approved_tools: ['close_ticket'] });

    state.input = 'Close ticket 456';
    await state.submit(submitEvent());
    expect(requests[2]).not.toHaveProperty('approved_tools');
    expect(requests[2]?.messages).toEqual([
      { role: 'user', content: 'Close ticket 123' },
      { role: 'assistant', content: 'Done' },
      { role: 'user', content: 'Close ticket 456' }
    ]);
  });

  it('hydrates prompt fields from replayRequestId via the audited payload API', async () => {
    const reqId = '11111111-1111-1111-1111-111111111111';
    const handler = vi.fn(async (req: Request) => {
      route(req, 'GET', `/api/v1/requests/${reqId}/payload`);
      return json({
        request_id: reqId,
        input: {
          messages: [
            { role: 'system', content: 'Be concise.' },
            { role: 'user', content: 'Explain GIN indexes.' },
            { role: 'assistant', content: 'GIN stands for Generalized Inverted Index.' },
            { role: 'user', content: 'When should I use them?' }
          ]
        },
        output: 'Use them for full-text search and JSONB.',
        tool_calls: null,
        byte_size: 256,
        captured_at: '2026-04-01T12:00:00Z',
        expires_at: '2026-04-08T12:00:00Z',
        policy_id: null
      });
    });
    serve(handler);

    const state = mountState(
      () =>
        new PlaygroundState({
          route: 'support-chat',
          surface: 'openai',
          operation: 'generation',
          replayRequestId: reqId
        })
    ).value;

    await eventually(() => expect(state.replayLoaded).toBe(true));

    expect(handler).toHaveBeenCalledOnce();
    expect(state.replayError).toBe('');
    expect(state.replayLoading).toBe(false);
    expect(state.systemPrompt).toBe('Be concise.');
    expect(state.messages).toEqual([
      { role: 'user', content: 'Explain GIN indexes.' },
      { role: 'assistant', content: 'GIN stands for Generalized Inverted Index.' }
    ]);
    expect(state.input).toBe('When should I use them?');
    expect(state.rawJson).toContain('Explain GIN indexes.');
  });

  it('falls back gracefully when replayRequestId payload is expired or unavailable', async () => {
    const reqId = '22222222-2222-2222-2222-222222222222';
    const handler = vi.fn(async (req: Request) => {
      route(req, 'GET', `/api/v1/requests/${reqId}/payload`);
      return json({ error: { code: 'not_found', message: 'payload not found or expired' } }, 404);
    });
    serve(handler);

    const state = mountState(
      () =>
        new PlaygroundState({
          route: 'support-chat',
          surface: 'anthropic',
          operation: 'generation',
          replayRequestId: reqId
        })
    ).value;

    await eventually(() => expect(state.replayError).not.toBe(''));

    expect(handler).toHaveBeenCalledOnce();
    expect(state.replayLoaded).toBe(false);
    expect(state.replayLoading).toBe(false);
    expect(state.model).toBe('support-chat');
    expect(state.surface).toBe('anthropic');
    expect(state.operation).toBe('generation');
  });
});
