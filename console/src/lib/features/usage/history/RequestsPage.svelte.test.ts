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
  expect(snippet()).toContain('/v1/messages');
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

it('guards Exports in the unified Export menu when request filters have unapplied edits', async () => {
  const createUrl = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:requests-export');
  const revokeUrl = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});
  try {
    const csvUrls: string[] = [];
    serve(
      routes({
        'GET /api/v1/auth/capabilities': () => json(capabilities),
        'GET /api/v1/requests': () => json({ items: [], next_cursor: null }),
        'GET /api/v1/requests/export.csv': (request) => {
          csvUrls.push(request.url);
          return new Response('id,route\n', { status: 200, headers: { 'Content-Type': 'text/csv; charset=utf-8' } });
        }
      }),
      ['read', 'usage']
    );

    const listState = $state(requestUrl.state(new URLSearchParams()));
    const { target } = mountWithState(RequestsPage, { listState }, { attach: true });

    await eventually(() => {
      expect(findControl(target, 'Model')).toBeDefined();
    });

    // Clean state: Export menu has no dirty notice
    expect(target.querySelector('.export-dirty-dot')).toBeNull();

    // Edit Model without clicking Apply
    setFieldValue(findControl(target, 'Model'), 'gpt-4o');
    flushSync();

    expect(target.textContent).toContain('Unapplied changes');
    expect(target.textContent).toContain('Unapplied filter changes');

    // Apply & export CSV applies the draft model filter and exports with it
    clickButton(target, 'Apply & export CSV');
    await eventually(() => {
      expect(csvUrls).toHaveLength(1);
      expect(new URL(csvUrls[0]).searchParams.get('model')).toBe('gpt-4o');
    });

    // Invalid status code blocks Apply & export CSV and surfaces validation error
    setFieldValue(findControl(target, 'Status code'), '-1');
    flushSync();

    clickButton(target, 'Apply & export CSV');
    flushSync();
    expect(target.textContent).toContain('Status code must be an integer');
    expect(csvUrls).toHaveLength(1);
  } finally {
    createUrl.mockRestore();
    revokeUrl.mockRestore();
  }
});
