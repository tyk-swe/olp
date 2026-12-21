import { afterEach, describe, expect, it, onTestFinished, vi } from 'vitest';
import { flushSync, getAllContexts, mount, unmount, type Component } from 'svelte';
import { json, route, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findControl, mountState, setFieldValue } from '#test/mount.js';
import { listRoutes } from '#lib/domain/routes/api.js';
import { simulateRouting } from '#lib/domain/routes/simulation.js';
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

describe('playground composer', () => {
  it('shows the surface of the selected Decisions dialect', () => {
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
  });

  it.each([
    ['translation', 'Use the audio upload form below.'],
    ['realtime', 'Use the local realtime event viewer below; it does not open a provider session.'],
    ['search', 'Use the public native client below with a route certified for this operation.']
  ] as const)('directs %s requests to their dedicated client', async (operation, error) => {
    const handler = vi.fn(() => json({}));
    serve(handler);
    const state = playground();
    state.model = 'route-a';
    state.composer = 'advanced';
    state.operation = operation;

    await state.submit(submitEvent());

    expect(state.validationError).toBe(error);
    expect(handler).not.toHaveBeenCalled();
  });
});
