import { afterEach, describe, expect, it, onTestFinished, vi } from 'vitest';
import { flushSync, getAllContexts, mount, unmount, type Component } from 'svelte';
import { json, route, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findControl, mountState, setFieldValue } from '#test/mount.js';
import { listRoutes } from '#lib/domain/routes/api.js';
import { simulateRouting } from '#lib/domain/routes/simulation.js';
import { continuationVersion } from './browserContinuation';
import {
  isFirstRequestVerified,
  resetFirstRequestVerification
} from '#lib/features/overview/setupVerification.svelte.js';
import PlaygroundPage from './PlaygroundPage.svelte';
import { PlaygroundState } from './playgroundState.svelte';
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
        messages: [{ role: 'user', content: 'Weather in Paris?' }],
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
});
