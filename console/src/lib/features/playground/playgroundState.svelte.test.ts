import { afterEach, describe, expect, it, onTestFinished, vi } from 'vitest';
import {
  flushSync,
  getAllContexts,
  mount,
  unmount,
  type Component
} from 'svelte';
import { json, route, serve } from '#lib/session/test/transport.js';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { eventually } from '#test/eventually.js';
import { mountState, setFieldValue } from '#test/mount.js';
import { listApiKeys } from '#lib/domain/api-keys/api.js';
import { listRoutes } from '#lib/domain/routes/api.js';
import { simulateRouting } from '#lib/features/routes/api.js';
import AgentResources from '#lib/features/resources/AgentResources.svelte';
import NativeResources from '#lib/features/resources/NativeResources.svelte';
import CostCalculator from '#lib/features/usage/CostCalculator.svelte';
import PlaygroundPage from './PlaygroundPage.svelte';
import { PlaygroundState } from './playgroundState.svelte';
import { playgroundTemplates } from '#lib/requestTemplates.js';

vi.mock(import('#lib/domain/routes/api.js'), async (importOriginal) => ({
  ...(await importOriginal()),
  listRoutes: vi.fn().mockResolvedValue([])
}));
vi.mock(import('#lib/features/routes/api.js'), async (importOriginal) => ({
  ...(await importOriginal()),
  simulateRouting: vi.fn().mockResolvedValue([])
}));
vi.mock('#lib/domain/api-keys/api.js', () => ({
  listApiKeys: vi.fn().mockResolvedValue([])
}));

afterEach(() => {
  vi.mocked(listRoutes).mockResolvedValue([]);
  vi.mocked(simulateRouting).mockResolvedValue([]);
});

function playground(): PlaygroundState {
  return mountState(() => new PlaygroundState()).value;
}

function mountInHarness(
  components: readonly Component[],
  options: { attachToBody?: boolean } = {}
): HTMLDivElement {
  const mounted = mountState(
    ({ target }) => {
      const context = getAllContexts();
      return components.map((component) =>
        mount(component, { target, context })
      );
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

const publishedRoute = {
  id: 'active-id',
  slug: 'route-a',
  state: 'active' as const,
  latest_revision: {
    operations: ['generation', 'vector_store', 'agent_resource']
  }
};

function listPublishedRoutes() {
  vi.mocked(listRoutes, { partial: true, deep: true }).mockResolvedValue([
    {
      ...publishedRoute,
      id: 'retired-id',
      slug: 'old-route',
      state: 'retired'
    },
    publishedRoute
  ]);
}

describe('playground composer', () => {
  it('offers retired routes for retained lists and only serving routes for new requests and estimates', async () => {
    listPublishedRoutes();
    serve(
      (request) => {
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/auth/capabilities')
          return json({
            local_login_enabled: false,
            oidc_login_enabled: true
          });
        if (path === '/api/v1/provider-resource-contracts')
          return json({
            endpoints: [
              {
                operation: 'vector_store',
                surface: 'openai',
                kind: 'vector_store',
                action: 'create',
                method: 'POST',
                pattern: '/v1/vector_stores',
                ancestors: [],
                metered: true
              },
              {
                operation: 'vector_store',
                surface: 'openai',
                kind: 'vector_store',
                action: 'list',
                method: 'GET',
                pattern: '/v1/vector_stores',
                ancestors: [],
                metered: true
              }
            ]
          });
        return json({ items: [] });
      },
      ['read']
    );
    const target = mountInHarness([
      PlaygroundPage,
      AgentResources,
      NativeResources,
      CostCalculator
    ]);
    const values = (selector: string) =>
      Array.from(
        target.querySelectorAll<HTMLOptionElement>(selector),
        (option) => option.value
      );

    await eventually(() => {
      expect(values('#playground-routes option')).toEqual(['route-a']);
      expect(
        values('select option').filter((value) => value === 'route-a')
      ).toHaveLength(3);
      expect(values('select option')).not.toContain('old-route');
      expect(target.querySelector('form.route-form select')).toHaveProperty(
        'value',
        'route-a'
      );
    });

    const action = target.querySelector<HTMLSelectElement>(
      'section[aria-labelledby="native-resources-title"] select:has(option[value="GET /v1/vector_stores"])'
    );
    if (!action) throw new Error('Missing native resource action');
    const choose = (select: HTMLSelectElement, value: string) =>
      setFieldValue(select, value, 'change');
    choose(action, 'GET /v1/vector_stores');
    const nativeRoutes =
      'section[aria-labelledby="native-resources-title"] select:has(option[value="route-a"])';
    expect(values(`${nativeRoutes} option`)).toEqual([
      '',
      'old-route',
      'route-a'
    ]);
    const routeSelect = target.querySelector<HTMLSelectElement>(nativeRoutes);
    if (!routeSelect) throw new Error('Missing native resource route');
    choose(routeSelect, 'old-route');
    choose(action, 'POST /v1/vector_stores');
    expect(values(`${nativeRoutes} option`)).toEqual(['', 'route-a']);
    expect(target.querySelector(nativeRoutes)).toHaveProperty('value', '');
  });

  it('shows the surface of the selected Decisions dialect', () => {
    serve(() => json({}));
    const target = mountInHarness([PlaygroundPage], { attachToBody: true });
    const control = (name: string) =>
      Array.from(target.querySelectorAll('label')).find(
        (label) => label.textContent?.trim() === name
      )?.control;
    const select = (label: string, value: string) => {
      const element = control(label);
      if (!(element instanceof HTMLSelectElement))
        throw new Error(`Missing ${label} select`);
      element.value = value;
      element.dispatchEvent(new Event('change', { bubbles: true }));
      flushSync();
    };
    control('Advanced')?.click();
    flushSync();
    select('Operation', 'decision');
    const surface = control('Client surface');
    expect(surface).toHaveProperty('value', 'openai');
    select('Registered native dialect', 'gemini-decisions');
    expect(surface).toHaveProperty('value', 'gemini');
    select('Registered native dialect', 'systemone');
    expect(surface).toHaveProperty('value', 'openai');
  });

  it('applies a selected example to its operation, dialect and request', () => {
    const state = playground();
    const template = playgroundTemplates.find((item) => item.nativeDialect);
    expect(template).toBeDefined();
    if (!template) return;

    state.applyTemplate(template.key);

    expect(state.templateKey).toBe(template.key);
    expect(state.operation).toBe(template.operation);
    expect(state.nativeDialect).toBe(template.nativeDialect);
    expect(state.inspectDialect).toBe(template.inspectDialect ?? '');
    expect(JSON.parse(state.rawJson)).toEqual(template.request);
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
      return json({
        id: 'response',
        model: 'route-a',
        output_text: 'Hello back',
        latency_ms: 1,
        routing: [],
        tool_calls: []
      });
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
    await eventually(() =>
      expect(state.mutation.data?.output_text).toBe('Hello back')
    );
  });

  it('sends an advanced request and reports invalid JSON before dispatch', async () => {
    const handler = vi.fn(async (request: Request) => {
      route(request, 'POST', '/api/v1/playground');
      expect(await request.json()).toMatchObject({
        model: 'route-a',
        operation: 'generation',
        request: { messages: [{ role: 'user', content: 'Hello' }] }
      });
      return json({
        id: 'response',
        model: 'route-a',
        output_text: 'Done',
        latency_ms: 1,
        routing: [],
        tool_calls: []
      });
    });
    serve(handler);
    const state = playground();
    state.model = 'route-a';
    state.composer = 'advanced';
    state.rawJson = '{broken';

    await state.submit(submitEvent());
    expect(state.validationError).toBeTruthy();
    expect(handler).not.toHaveBeenCalled();
    state.rawJson = JSON.stringify({
      messages: [{ role: 'user', content: 'Hello' }]
    });
    await state.submit(submitEvent());
    expect(state.validationError).toBe('');
    expect(handler).toHaveBeenCalledOnce();
    await eventually(() =>
      expect(state.mutation.data?.output_text).toBe('Done')
    );
  });

  it.each([
    ['translation', 'Use the audio upload form below.'],
    [
      'realtime',
      'Use the local realtime event viewer below; it does not open a provider session.'
    ],
    [
      'search',
      'Use the public native client below with a route certified for this operation.'
    ]
  ] as const)(
    'directs %s requests to their dedicated client',
    async (operation, error) => {
      const handler = vi.fn(() => json({}));
      serve(handler);
      const state = playground();
      state.model = 'route-a';
      state.composer = 'advanced';
      state.operation = operation;

      await state.submit(submitEvent());

      expect(state.validationError).toBe(error);
      expect(handler).not.toHaveBeenCalled();
    }
  );

  it('does not run an unverified stream and clears a disabled capability check', async () => {
    const handler = vi.fn(() => json({}));
    serve(handler);
    const state = playground();
    state.model = 'unknown-route';
    state.input = 'Hello';
    flushSync();

    state.toggleStream(true);
    expect(state.streamCheck).toBe('unknown');
    await state.submit(submitEvent());
    expect(state.validationError).toBe(
      'Streaming has not been verified as available for this route.'
    );
    expect(handler).not.toHaveBeenCalled();
    state.toggleStream(false);
    expect(state.streamCheck).toBe('idle');
    expect(state.streamCheckMessage).toBe('');
  });

  it('blocks and re-enables streaming as routing preferences change', async () => {
    listPublishedRoutes();
    vi.mocked(simulateRouting).mockImplementation(async ({ preferences }) => [
      {
        eligible: !preferences?.ignore?.includes('provider-a'),
        priority: 1,
        provider_id: 'provider-a',
        strategy: 'weighted',
        target_id: 'target-a',
        upstream_model: 'model-a'
      }
    ]);
    const handler = vi.fn(async (request: Request) => {
      route(request, 'POST', '/api/v1/playground/stream');
      expect(await request.json()).toMatchObject({
        model: 'route-a',
        stream: true,
        routing: { ignore: [] }
      });
      return new Response('event: done\ndata: {}\n\n', {
        headers: { 'Content-Type': 'text/event-stream' }
      });
    });
    serve(handler);
    const state = playground();
    state.model = publishedRoute.slug;
    state.input = 'Hello';
    await eventually(() =>
      expect(state.selectedRoute?.slug).toBe(publishedRoute.slug)
    );
    flushSync();
    state.toggleStream(true);
    await eventually(() => expect(state.streamCheck).toBe('ok'));

    state.routing = '{"ignore":["provider-a"]}';
    await state.submit(submitEvent());
    expect(handler).not.toHaveBeenCalled();
    await eventually(() => expect(state.streamCheck).toBe('unsupported'));

    state.routing = '{"ignore":[]}';
    await eventually(() => expect(state.streamCheck).toBe('ok'));
    await state.submit(submitEvent());
    expect(handler).toHaveBeenCalledOnce();
  });

  it('defers API key loading until dry-run details open and debounces stream simulation with an AbortSignal', async () => {
    listPublishedRoutes();
    const signals: AbortSignal[] = [];
    vi.mocked(simulateRouting).mockImplementation(async (_input, signal) => {
      if (signal) signals.push(signal);
      return [
        {
          eligible: true,
          priority: 1,
          provider_id: 'provider-a',
          strategy: 'weighted',
          target_id: 'target-a',
          upstream_model: 'model-a'
        }
      ];
    });
    const state = playground();
    state.model = publishedRoute.slug;
    await eventually(() =>
      expect(state.selectedRoute?.slug).toBe(publishedRoute.slug)
    );
    expect(listApiKeys).not.toHaveBeenCalled();

    state.dryRunOpen = true;
    await eventually(() => expect(listApiKeys).toHaveBeenCalledOnce());

    flushSync();
    state.toggleStream(true);
    await eventually(() => expect(state.streamCheck).toBe('ok'));
    expect(simulateRouting).toHaveBeenCalledTimes(1);

    state.routing = '{"ignore":["a"]}';
    state.routing = '{"ignore":["b"]}';
    state.routing = '{"ignore":[]}';
    expect(simulateRouting).toHaveBeenCalledTimes(1);
    await eventually(() => expect(simulateRouting).toHaveBeenCalledTimes(2));
    expect(signals.length).toBe(2);
    expect(signals[1]).toBeInstanceOf(AbortSignal);
  });

  it('aborts in-flight streams and clears playground output when the principal changes', async () => {
    listPublishedRoutes();
    const listeners: Array<() => void> = [];
    vi.spyOn(authLifecycle, 'onPrincipalChange').mockImplementation(
      (listener) => {
        listeners.push(listener);
        return () => {};
      }
    );
    const pending = Promise.withResolvers<Response>();
    let streamSignal: AbortSignal | undefined;
    serve((request) => {
      streamSignal = request.signal;
      return pending.promise;
    });
    vi.mocked(simulateRouting).mockResolvedValue([
      {
        eligible: true,
        priority: 1,
        provider_id: 'provider-a',
        strategy: 'weighted',
        target_id: 'target-a',
        upstream_model: 'model-a'
      }
    ]);
    const state = playground();
    state.model = publishedRoute.slug;
    state.input = 'Hello';
    await eventually(() =>
      expect(state.selectedRoute?.slug).toBe(publishedRoute.slug)
    );
    flushSync();
    state.toggleStream(true);
    await eventually(() => expect(state.streamCheck).toBe('ok'));

    const run = state.submit(submitEvent());
    await eventually(() => expect(streamSignal).toBeDefined());

    for (const notify of listeners) notify();
    expect(streamSignal?.aborted).toBe(true);
    expect(state.streaming).toBe(false);
    expect(state.completedRequest).toBeNull();
    expect(state.streamText).toBe('');

    pending.resolve(
      new Response('event: done\ndata: {}\n\n', {
        headers: { 'Content-Type': 'text/event-stream' }
      })
    );
    await run;
    expect(state.streamDone).toBeNull();
    expect(state.streamText).toBe('');
  });

  it('keeps the new principal’s unary response when a stale submission finishes later', async () => {
    listPublishedRoutes();
    const listeners: Array<() => void> = [];
    vi.spyOn(authLifecycle, 'onPrincipalChange').mockImplementation(
      (listener) => {
        listeners.push(listener);
        return () => {};
      }
    );
    const first = Promise.withResolvers<Response>();
    const second = Promise.withResolvers<Response>();
    let calls = 0;
    serve(() => (++calls === 1 ? first.promise : second.promise));

    const state = playground();
    state.model = publishedRoute.slug;
    state.input = 'First prompt';
    await eventually(() =>
      expect(state.selectedRoute?.slug).toBe(publishedRoute.slug)
    );

    const firstRun = state.submit(submitEvent());
    await eventually(() => expect(calls).toBe(1));

    for (const notify of listeners) notify();
    state.input = 'Second prompt';
    const secondRun = state.submit(submitEvent());
    await eventually(() => expect(calls).toBe(2));

    second.resolve(
      json({
        id: 'req-2',
        model: publishedRoute.slug,
        output_text: 'second principal answer',
        latency_ms: 12,
        routing: [],
        tool_calls: []
      })
    );
    await secondRun;
    await eventually(() =>
      expect(state.mutation.data?.output_text).toBe('second principal answer')
    );

    first.resolve(
      json({
        id: 'req-1',
        model: publishedRoute.slug,
        output_text: 'stale principal answer',
        latency_ms: 99,
        routing: [],
        tool_calls: []
      })
    );
    await firstRun;
    flushSync();
    expect(state.mutation.data?.output_text).toBe('second principal answer');
  });
});
