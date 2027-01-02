import { flushSync } from 'svelte';
import { expect, it, onTestFinished, vi } from 'vitest';
import { goto } from '$app/navigation';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import RequestsPage from './RequestsPage.svelte';
import { requestUrl } from './requestListState.js';

const mockPage = vi.hoisted(() => ({ url: new URL('http://console.test/requests') }));

vi.mock('$app/navigation', () => ({ goto: vi.fn() }));
vi.mock('$app/state', () => ({ page: mockPage }));

const capabilities = { local_login_enabled: true, oidc_login_enabled: false, limits_enforced: true };

it('validates the filters before opening a request and keeps the other filters in the detail URL', async () => {
  serve(routes({ 'GET /api/v1/auth/capabilities': capabilities }), ['read', 'usage']);
  const listState = $state(requestUrl.state(new URLSearchParams()));
  const { target } = mountWithState(RequestsPage, { listState }, { attach: true });
  const id = '123e4567-e89b-12d3-a456-426614174000';
  await eventually(() => expect(findControl(target, 'Request / Trace ID')).toBeDefined());
  setFieldValue(findControl(target, 'Request / Trace ID'), id);
  setFieldValue(findControl(target, 'Status code'), '-1');
  clickButton(target, 'Apply');
  expect(target.textContent).toContain('Status code must be an integer');
  expect(goto).not.toHaveBeenCalled();

  setFieldValue(findControl(target, 'Status code'), '429');
  clickButton(target, 'Apply');
  expect(vi.mocked(goto).mock.calls.at(-1)?.[0]).toBe(`/requests/${id}?status_code=429`);
});

it('clears only session_id from the URL when clicking Clear session in the summary strip', async () => {
  serve(
    routes({
      'GET /api/v1/auth/capabilities': () => json(capabilities),
      'GET /api/v1/requests': () =>
        json({
          items: [
            {
              id: 'req-1',
              session_id: 'sess-42',
              route: 'support-chat',
              operation: 'generation',
              surface: 'openai-chat',
              status_code: 200,
              attempt_count: 1,
              first_byte_ms: 120,
              total_latency_ms: 480,
              input_tokens: 100,
              output_tokens: 50,
              cached_input_tokens: 0,
              cache_write_input_tokens: 0,
              started_at: '2026-01-01T12:00:00Z'
            }
          ],
          next_cursor: null
        }),
      'GET /api/v1/sessions/sess-42/summary': () =>
        json({
          session_id: 'sess-42',
          request_count: 1,
          error_count: 0,
          total_latency_ms: 480,
          avg_latency_ms: 480,
          max_latency_ms: 480,
          input_tokens: 100,
          output_tokens: 50,
          cached_input_tokens: 0,
          cache_write_input_tokens: 0,
          estimated_cost: '0.0010',
          currency: 'USD',
          unpriced_count: 0
        })
    }),
    ['read', 'usage']
  );

  mockPage.url = new URL('http://console.test/requests?session_id=sess-42&status_class=errors');
  onTestFinished(() => {
    mockPage.url = new URL('http://console.test/requests');
  });

  const listState = $state(requestUrl.state(mockPage.url.searchParams));
  const { target } = mountWithState(RequestsPage, { listState }, { attach: true });

  await eventually(() => {
    expect(target.textContent).toContain('sess-42');
  });

  clickButton(target, 'Clear session');
  expect(vi.mocked(goto).mock.calls.at(-1)?.[0]).toBe('/requests?status_class=errors');
});

it('sets document.title to Requests on the list view and Request <requestId> on detail views', async () => {
  serve(
    routes({
      'GET /api/v1/auth/capabilities': () => json(capabilities),
      'GET /api/v1/requests': () => json({ items: [], next_cursor: null }),
      'GET /api/v1/requests/req-42': () => json({ id: 'req-42', attempts: [] })
    }),
    ['read', 'usage']
  );

  const listState = $state(requestUrl.state(new URLSearchParams()));
  const listView = mountWithState(RequestsPage, { listState });
  expect(document.title.startsWith('Requests · ')).toBe(true);
  await listView.unmount();

  const detailState = $state(requestUrl.state(new URLSearchParams()));
  mountWithState(RequestsPage, { requestId: 'req-42', listState: detailState });
  expect(document.title.startsWith('Request req-42 · ')).toBe(true);
});

it('renders Open in Playground with resolved route slug and opens multi-language code export for authorized users', async () => {
  const routeId = '11111111-1111-4111-8111-111111111111';
  serve(
    routes({
      'GET /api/v1/auth/capabilities': () => json(capabilities),
      'GET /api/v1/requests/req-100': () =>
        json({
          id: 'req-100',
          route: routeId,
          surface: 'anthropic',
          operation: 'generation',
          runtime_generation_id: 'gen-1',
          started_at: '2026-12-24T00:00:00Z',
          attempts: []
        }),
      [`GET /api/v1/routes/${routeId}`]: () => json({ id: routeId, slug: 'support-chat' })
    }),
    ['read', 'usage', 'playground']
  );

  const detailState = $state(requestUrl.state(new URLSearchParams()));
  const { target } = mountWithState(RequestsPage, { requestId: 'req-100', listState: detailState }, { attach: true });

  await eventually(() => {
    const link = target.querySelector<HTMLAnchorElement>('header a[href*="/playground"]');
    expect(link?.textContent?.trim()).toBe('Open in Playground');
    expect(link?.getAttribute('href')).toBe('/playground?route=support-chat&surface=anthropic&operation=generation');
  });

  clickButton(target, 'Export code');
  flushSync();

  const dialog = target.querySelector('dialog[open]');
  expect(dialog).not.toBeNull();
  expect(dialog?.textContent).toContain('Metadata-based template');
  expect(dialog?.textContent).toContain('$OLP_API_KEY');

  const snippetEl = () => target.querySelector<HTMLElement>('[data-testid="export-code-snippet"]');
  const snippet = () => snippetEl()?.textContent ?? '';
  expect(snippetEl()?.tagName).toBe('PRE');
  expect(snippetEl()?.classList.contains('code-block')).toBe(true);
  expect(snippetEl()?.getAttribute('role')).toBe('region');
  expect(snippetEl()?.getAttribute('aria-label')).toBe('Exported code snippet');
  expect(snippetEl()?.getAttribute('tabindex')).toBe('0');
  expect(snippetEl()?.style.maxHeight).toBe('26rem');
  expect(snippet()).toContain('/anthropic/v1/messages');
  expect(snippet()).toContain('"model": "support-chat"');
  expect(snippet()).toContain('$OLP_API_KEY');
  expect(snippet()).toContain('Replace with your test prompt.');

  findControl(target, 'Python').click();
  flushSync();
  expect(snippet()).toContain('from anthropic import Anthropic');
  expect(snippet()).toContain('os.environ["OLP_API_KEY"]');
  expect(snippet()).toContain('model="support-chat"');
  expect(snippetEl()?.getAttribute('role')).toBe('region');
  expect(snippetEl()?.getAttribute('aria-label')).toBe('Exported code snippet');
  expect(snippetEl()?.getAttribute('tabindex')).toBe('0');
  expect(snippetEl()?.style.maxHeight).toBe('26rem');

  findControl(target, 'TypeScript').click();
  flushSync();
  expect(snippet()).toContain("import Anthropic from '@anthropic-ai/sdk'");
  expect(snippet()).toContain('process.env.OLP_API_KEY');
  expect(snippet()).toContain('"model": "support-chat"');
  expect(snippetEl()?.getAttribute('role')).toBe('region');
  expect(snippetEl()?.getAttribute('aria-label')).toBe('Exported code snippet');
  expect(snippetEl()?.getAttribute('tabindex')).toBe('0');
  expect(snippetEl()?.style.maxHeight).toBe('26rem');
});

it('hides Open in Playground without playground permission while keeping Export code available', async () => {
  serve(
    routes({
      'GET /api/v1/auth/capabilities': () => json(capabilities),
      'GET /api/v1/requests/req-viewer': () =>
        json({
          id: 'req-viewer',
          route: 'chat-prod',
          surface: 'openai',
          operation: 'generation',
          runtime_generation_id: 'gen-1',
          started_at: '2026-12-24T00:00:00Z',
          attempts: []
        })
    }),
    ['read', 'usage']
  );

  const detailState = $state(requestUrl.state(new URLSearchParams()));
  const { target } = mountWithState(
    RequestsPage,
    { requestId: 'req-viewer', listState: detailState },
    { attach: true }
  );

  await eventually(() => {
    const buttons = [...target.querySelectorAll('header button')].map((button) => button.textContent?.trim());
    expect(buttons).toContain('Export code');
  });

  expect(target.querySelector('header a[href*="/playground"]')).toBeNull();
});

it('shows a clear fallback note in Export code for unsupported surfaces or non-generation operations', async () => {
  serve(
    routes({
      'GET /api/v1/auth/capabilities': () => json(capabilities),
      'GET /api/v1/requests/req-embed': () =>
        json({
          id: 'req-embed',
          route: 'embed-prod',
          surface: 'native',
          operation: 'embeddings',
          runtime_generation_id: 'gen-1',
          started_at: '2026-12-24T00:00:00Z',
          attempts: []
        })
    }),
    ['read', 'usage', 'playground']
  );

  const detailState = $state(requestUrl.state(new URLSearchParams()));
  const { target } = mountWithState(RequestsPage, { requestId: 'req-embed', listState: detailState }, { attach: true });

  await eventually(() => {
    const link = target.querySelector<HTMLAnchorElement>('header a[href*="/playground"]');
    expect(link?.getAttribute('href')).toBe('/playground?route=embed-prod&surface=native&operation=embeddings');
  });

  clickButton(target, 'Export code');
  flushSync();

  expect(target.querySelector('[data-testid="export-code-snippet"]')).toBeNull();
  expect(target.querySelector('dialog[open]')?.textContent).toContain('only supports OpenAI, Anthropic, and Gemini');
  expect(target.querySelector('dialog[open]')?.textContent).toContain('native');
});

it('shows a clear fallback note in Export code for non-generation operations on a supported surface', async () => {
  serve(
    routes({
      'GET /api/v1/auth/capabilities': () => json(capabilities),
      'GET /api/v1/requests/req-openai-embed': () =>
        json({
          id: 'req-openai-embed',
          route: 'embed-openai',
          surface: 'openai',
          operation: 'embeddings',
          runtime_generation_id: 'gen-1',
          started_at: '2026-12-24T00:00:00Z',
          attempts: []
        })
    }),
    ['read', 'usage', 'playground']
  );

  const detailState = $state(requestUrl.state(new URLSearchParams()));
  const { target } = mountWithState(
    RequestsPage,
    { requestId: 'req-openai-embed', listState: detailState },
    { attach: true }
  );

  await eventually(() => {
    const link = target.querySelector<HTMLAnchorElement>('header a[href*="/playground"]');
    expect(link?.getAttribute('href')).toBe('/playground?route=embed-openai&surface=openai&operation=embeddings');
  });

  clickButton(target, 'Export code');
  flushSync();

  expect(target.querySelector('[data-testid="export-code-snippet"]')).toBeNull();
  expect(target.querySelector('dialog[open]')?.textContent).toContain('chat and generation templates only');
  expect(target.querySelector('dialog[open]')?.textContent).toContain('Embeddings');
});

it('isolates concurrent CSV and JSONL export errors, clears them on applied filter change, and aborts on unmount', async () => {
  const createUrl = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:requests-export');
  const revokeUrl = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});
  const jsonlPending = Promise.withResolvers<Response>();
  let csvAbortSignal!: AbortSignal;
  let csvCalls = 0;

  try {
    serve(
      routes({
        'GET /api/v1/auth/capabilities': () => json(capabilities),
        'GET /api/v1/requests': () => json({ items: [], next_cursor: null }),
        'GET /api/v1/requests/export.csv': (request) => {
          csvCalls += 1;
          csvAbortSignal = request.signal;
          if (csvCalls === 1) {
            return json({ title: 'Requests CSV failed', status: 500 }, 500);
          }
          return new Promise<Response>((_resolve, reject) => {
            request.signal.addEventListener(
              'abort',
              () => {
                const err = new Error('aborted');
                err.name = 'AbortError';
                reject(err);
              },
              { once: true }
            );
          });
        },
        'GET /api/v1/requests/export.jsonl': () => jsonlPending.promise
      }),
      ['read', 'usage']
    );

    const listState = $state(requestUrl.state(new URLSearchParams()));
    const { target, unmount } = mountWithState(RequestsPage, { listState }, { attach: true });

    await eventually(() => {
      expect(target.textContent).toContain('Export CSV');
      expect(target.textContent).toContain('Export JSONL');
    });

    clickButton(target, 'Export CSV');
    clickButton(target, 'Export JSONL');

    await eventually(() => {
      expect(target.textContent).toContain('CSV export failed');
      expect(target.textContent).toContain('Requests CSV failed');
    });

    // JSONL completing must not clear the CSV error banner.
    jsonlPending.resolve(
      new Response('{"id":"req-1"}\n', {
        status: 200,
        headers: { 'Content-Type': 'application/x-ndjson; charset=utf-8' }
      })
    );
    await eventually(() => {
      expect(createUrl).toHaveBeenCalledTimes(1);
    });
    expect(target.textContent).toContain('Requests CSV failed');

    // Updating applied filters clears stale export errors.
    listState.applied = { ...listState.applied, route: 'support-chat' };
    flushSync();
    await eventually(() => {
      expect(target.textContent).not.toContain('Requests CSV failed');
    });

    // Unmounting while a CSV export is in flight aborts the request and prevents downloadBlob.
    clickButton(target, 'Export CSV');
    await eventually(() => {
      expect(csvCalls).toBe(2);
      expect(csvAbortSignal.aborted).toBe(false);
    });

    await unmount();
    expect(csvAbortSignal.aborted).toBe(true);
    expect(createUrl).toHaveBeenCalledTimes(1);
  } finally {
    createUrl.mockRestore();
    revokeUrl.mockRestore();
  }
});

it('renders Requests, Traces, and Sessions tabs preserving shared filters and loads grouped traces and sessions', async () => {
  const traceId = '4bf92f3577b34da6a3ce929d0e0e4736';
  let tracesQuery = '';
  let sessionsQuery = '';

  serve(
    routes({
      'GET /api/v1/auth/capabilities': () => json(capabilities),
      'GET /api/v1/requests': () => json({ items: [], next_cursor: null }),
      'GET /api/v1/traces': ({ url }) => {
        tracesQuery = new URL(url, 'http://localhost').search;
        return json({
          items: [
            {
              trace_id: traceId,
              latest_activity_at: '2026-05-01T12:05:00Z',
              first_started_at: '2026-05-01T12:04:57Z',
              primary_route: 'support-agent',
              primary_operation: 'generation',
              request_count: 3,
              span_count: 6,
              error_count: 1,
              total_duration_ms: 2410,
              input_tokens: 4820,
              output_tokens: 1190,
              cached_input_tokens: 0,
              estimated_cost: '0.0184',
              charge: '0.0184',
              currency: 'USD',
              unpriced: false
            }
          ],
          next_cursor: null
        });
      },
      'GET /api/v1/requests/sessions': ({ url }) => {
        sessionsQuery = new URL(url, 'http://localhost').search;
        return json({
          items: [
            {
              session_id: 'chat-session-42',
              request_count: 4,
              error_count: 0,
              total_latency_ms: 3200,
              avg_latency_ms: 800,
              max_latency_ms: 1100,
              wall_duration_ms: 12000,
              first_started_at: '2026-05-01T12:00:00Z',
              last_completed_at: '2026-05-01T12:00:12Z',
              input_tokens: 1500,
              output_tokens: 450,
              cached_input_tokens: 200,
              cache_write_input_tokens: 0,
              estimated_cost: '0.0095',
              charge: '0.0095',
              currency: 'USD',
              unpriced_count: 0
            }
          ],
          next_cursor: null
        });
      }
    }),
    ['read', 'usage']
  );

  // Traces tab with shared status_class=errors filter.
  mockPage.url = new URL('http://console.test/requests?view=traces&status_class=errors');
  onTestFinished(() => {
    mockPage.url = new URL('http://console.test/requests');
  });

  const tracesState = $state(requestUrl.state(mockPage.url.searchParams));
  const tracesView = mountWithState(RequestsPage, { listState: tracesState }, { attach: true });

  await eventually(() => {
    expect(tracesView.target.textContent).toContain('support-agent');
    expect(tracesView.target.textContent).toContain('6 spans · 3 reqs');
    expect(tracesView.target.textContent).toContain('1 error');
  });

  expect(tracesQuery).toContain('status_class=errors');
  expect(tracesQuery).not.toContain('view=');

  const navLinks = Array.from(
    tracesView.target.querySelectorAll<HTMLAnchorElement>('nav[aria-label="Request explorer views"] a')
  );
  expect(navLinks.map((a) => a.textContent?.trim())).toEqual(['Requests', 'Traces', 'Sessions']);
  expect(navLinks[0].getAttribute('href')).toBe('/requests?status_class=errors');
  expect(navLinks[1].getAttribute('aria-current')).toBe('page');
  expect(navLinks[2].getAttribute('href')).toBe('/requests?view=sessions&status_class=errors');

  const waterfallLink = tracesView.target.querySelector<HTMLAnchorElement>(
    `a[href="/traces/${traceId}?return=view%3Dtraces%26status_class%3Derrors"]`
  );
  expect(waterfallLink).not.toBeNull();
  await tracesView.unmount();

  // Sessions tab with shared route filter.
  mockPage.url = new URL('http://console.test/requests?view=sessions&route=support-agent');
  const sessionsState = $state(requestUrl.state(mockPage.url.searchParams));
  const sessionsView = mountWithState(RequestsPage, { listState: sessionsState }, { attach: true });

  await eventually(() => {
    expect(sessionsView.target.textContent).toContain('chat-session-42');
    expect(sessionsView.target.textContent).toContain('1 session on this page');
  });

  expect(sessionsQuery).toContain('route=support-agent');
  expect(sessionsQuery).not.toContain('view=');

  const sessionLink = sessionsView.target.querySelector<HTMLAnchorElement>(
    'a[href="/requests?from=sessions&route=support-agent&session_id=chat-session-42"]'
  );
  expect(sessionLink).not.toBeNull();
  await sessionsView.unmount();
});

it.each([
  ['requests', 'http://console.test/requests'],
  ['traces', 'http://console.test/requests?view=traces'],
  ['sessions', 'http://console.test/requests?view=sessions']
] as const)(
  'clears invalid input and client-side validation error on Reset while staying on the %s tab',
  async (view, url) => {
    serve(
      routes({
        'GET /api/v1/auth/capabilities': () => json(capabilities),
        'GET /api/v1/requests': () => json({ items: [], next_cursor: null }),
        'GET /api/v1/traces': () => json({ items: [], next_cursor: null }),
        'GET /api/v1/requests/sessions': () => json({ items: [], next_cursor: null })
      }),
      ['read', 'usage']
    );

    mockPage.url = new URL(url);
    onTestFinished(() => {
      mockPage.url = new URL('http://console.test/requests');
    });

    const listState = $state(requestUrl.state(mockPage.url.searchParams));
    const { target } = mountWithState(RequestsPage, { listState }, { attach: true });

    await eventually(() => expect(findControl(target, 'Status code')).toBeDefined());

    const statusInput = findControl(target, 'Status code');
    setFieldValue(statusInput, '-1');
    clickButton(target, 'Apply');
    expect(target.textContent).toContain('Status code must be an integer');

    clickButton(target, 'Reset');
    flushSync();

    expect(target.textContent).not.toContain('Status code must be an integer');
    expect(statusInput.value).toBe('');
    expect(listState.view).toBe(view === 'requests' ? '' : view);
  }
);
