import { createQuery } from '@tanstack/svelte-query';
import { getAllContexts, mount, unmount } from 'svelte';
import { expect, it, onTestFinished } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, mountState } from '#test/mount.js';
import { getRequest } from './api.js';
import RequestTimeline from './RequestTimeline.svelte';

it.each([
  ['bypass', 'no_store', ' · Caller opted out (no-store)'],
  ['miss', 'refresh', ' · Caller requested a refresh (no-cache)'],
  ['bypass', 'multiple_choices', ' · More than one response choice'],
  ['bypass', 'backend_unavailable', ' · Cache backend unavailable'],
  ['bypass', undefined, ' · Reason not recorded'],
  ['miss', undefined, ''],
  ['hit', undefined, '']
])('shows the %s result with reason %s only when appropriate', async (result, reason, suffix) => {
  serve(() => json({ cache_result: result, cache_lookup_reason: reason, attempts: [] }), ['read', 'usage']);
  const { target, value: component } = mountState(({ target }) => {
    const detail = createQuery(() => ({
      queryKey: ['request', result, reason],
      queryFn: () => getRequest('request-id')
    }));
    return mount(RequestTimeline, { target, props: { detail }, context: getAllContexts() });
  });
  onTestFinished(() => unmount(component));
  await eventually(() =>
    expect(target.querySelector('p.muted')?.textContent?.trim()).toBe(`Response cache: ${result}${suffix}`)
  );
});

it('shows why a timeline did not load and loads it on retry', async () => {
  let reachable = false;
  serve(
    () =>
      reachable
        ? json({ cache_result: 'hit', attempts: [] })
        : json({ title: 'Service Unavailable', status: 503, detail: 'Request history is unavailable.' }, 503),
    ['read', 'usage']
  );
  const { target, value: component } = mountState(({ target }) => {
    const detail = createQuery(() => ({
      queryKey: ['request', 'retried'],
      queryFn: () => getRequest('request-id'),
      retry: false
    }));
    return mount(RequestTimeline, { target, props: { detail }, context: getAllContexts() });
  });
  onTestFinished(() => unmount(component));
  await eventually(() =>
    expect(target.querySelector('[role="alert"]')?.textContent).toContain('Request history is unavailable.')
  );

  reachable = true;
  clickButton(target, 'Try again');
  await eventually(() => expect(target.querySelector('p.muted')?.textContent?.trim()).toBe('Response cache: hit'));
  expect(target.querySelector('[role="alert"]')).toBeNull();
});

it.each([
  ['https://traces.example.test/trace/abc', 'https://traces.example.test/trace/abc'],
  [undefined, undefined]
])('renders the trace ID waterfall link and optional external viewer %s', async (traceURL, href) => {
  const traceID = '13579bdf02468ace13579bdf02468ace';
  serve(() => json({ id: 'request-id', trace_id: traceID, trace_url: traceURL, attempts: [] }), ['read', 'usage']);
  const { target, value: component } = mountState(({ target }) => {
    const detail = createQuery(() => ({ queryKey: ['trace', traceURL], queryFn: () => getRequest('request-id') }));
    return mount(RequestTimeline, { target, props: { detail }, context: getAllContexts() });
  });
  onTestFinished(() => unmount(component));
  await eventually(() => expect(target.textContent).toContain(traceID));
  const link = [...target.querySelectorAll('a')].find((anchor) => anchor.textContent?.trim() === traceID);
  expect(link?.getAttribute('href')).toBe(`/traces/${traceID}`);
  const externalLink = [...target.querySelectorAll('a')].find(
    (anchor) => anchor.textContent?.trim() === 'External trace'
  );
  expect(externalLink?.getAttribute('href')).toBe(href);
  if (externalLink) expect(externalLink.relList.contains('noreferrer')).toBe(true);
});

it('links guardrail and pricing identifiers with copy buttons when authorized', async () => {
  serve(
    () =>
      json({
        id: 'request-id',
        route: 'chat-prod',
        operation: 'chat.completions',
        surface: 'openai',
        runtime_generation_id: 'gen-1',
        started_at: '2026-12-24T00:00:00Z',
        guardrail_decisions: [
          {
            guardrail_id: 'grd-pii-1',
            revision: '1',
            phase: 'input',
            action: 'block',
            outcome: 'blocked',
            latency_ms: 4
          }
        ],
        attempts: [
          {
            ordinal: 1,
            provider_id: 'prov-1',
            provider_name: 'OpenAI Primary',
            upstream_model: 'gpt-4o',
            started_at: '2026-12-24T00:00:00Z',
            committed: true,
            charge_status: 'billable',
            pricing_revision_id: 'rev-101',
            rate_card_revision_id: 'rcr-202',
            discount_id: 'disc-303'
          }
        ]
      }),
    ['read', 'usage']
  );

  const { target, value: component } = mountState(({ target }) => {
    const detail = createQuery(() => ({
      queryKey: ['request', 'policy-links'],
      queryFn: () => getRequest('request-id')
    }));
    return mount(RequestTimeline, { target, props: { detail }, context: getAllContexts() });
  });
  onTestFinished(() => unmount(component));

  await eventually(() => expect(target.textContent).toContain('grd-pii-1'));

  const linkFor = (text: string) =>
    [...target.querySelectorAll('a')].find((anchor) => anchor.textContent?.trim() === text);
  expect(linkFor('grd-pii-1')?.getAttribute('href')).toBe('/guardrails/policies');
  expect(linkFor('rev-101')?.getAttribute('href')).toBe('/pricing/revisions');
  expect(linkFor('rcr-202')?.getAttribute('href')).toBe('/pricing/rate-cards');
  expect(linkFor('disc-303')?.getAttribute('href')).toBe('/pricing/discounts');

  expect(target.querySelector('button[aria-label="Copy guardrail ID grd-pii-1"]')).not.toBeNull();
  expect(target.querySelector('button[aria-label="Copy pricing revision ID rev-101"]')).not.toBeNull();
  expect(target.querySelector('button[aria-label="Copy rate card revision ID rcr-202"]')).not.toBeNull();
  expect(target.querySelector('button[aria-label="Copy discount ID disc-303"]')).not.toBeNull();
});

it('exposes visible-label-first accessible names on request fact copy buttons', async () => {
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/routes') {
        return json({ items: [{ id: 'route-uuid-1', slug: 'chat-prod' }] });
      }
      if (path === '/api/v1/api-keys/key-uuid-1') {
        return json({ id: 'key-uuid-1', name: 'prod-worker' });
      }
      return json({
        id: 'req-001',
        route: 'chat-prod',
        api_key_id: 'key-uuid-1',
        operation: 'chat.completions',
        surface: 'openai',
        runtime_generation_id: 'gen-1',
        started_at: '2026-12-24T00:00:00Z',
        attempts: []
      });
    },
    ['read', 'usage']
  );

  const { target, value: component } = mountState(({ target }) => {
    const detail = createQuery(() => ({ queryKey: ['request', 'copy-names'], queryFn: () => getRequest('req-001') }));
    return mount(RequestTimeline, { target, props: { detail }, context: getAllContexts() });
  });
  onTestFinished(() => unmount(component));

  await eventually(() => {
    const buttons = [...target.querySelectorAll<HTMLButtonElement>('button')];
    const routeCopy = buttons.find((button) => button.textContent?.trim() === 'Copy ID for route route-uuid-1');
    const keyCopy = buttons.find((button) => button.textContent?.trim() === 'Copy ID for API key key-uuid-1');
    expect(routeCopy).toBeDefined();
    expect(routeCopy!.getAttribute('aria-label')).toBeNull();
    expect(keyCopy).toBeDefined();
    expect(keyCopy!.getAttribute('aria-label')).toBeNull();
  });
});

it('lazy-loads captured payload only on explicit click and toggles between structured and raw JSON views', async () => {
  let payloadFetches = 0;
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/requests/req-payload-1') {
        return json({
          id: 'req-payload-1',
          route: 'chat-prod',
          operation: 'generation',
          surface: 'openai',
          runtime_generation_id: 'gen-1',
          started_at: '2026-12-24T00:00:00Z',
          payload_captured: true,
          local_payload_available: true,
          local_payload_expires_at: '2026-12-25T00:00:00Z',
          attempts: [],
          feedback: []
        });
      }
      if (path === '/api/v1/requests/req-payload-1/payload') {
        payloadFetches += 1;
        return json({
          request_id: 'req-payload-1',
          policy_id: null,
          input: { system: 'You are helpful.', messages: [{ role: 'user', content: 'Refund [REDACTED_EMAIL]' }] },
          output: 'Refund issued.',
          tool_calls: [{ name: 'issue_refund', arguments: { id: 'inv-1' } }],
          byte_size: 256,
          captured_at: '2026-12-24T00:00:01Z',
          expires_at: '2026-12-25T00:00:00Z'
        });
      }
      return json({ items: [] });
    },
    ['read', 'usage', 'read_payloads']
  );

  const { target, value: component } = mountState(({ target }) => {
    const detail = createQuery(() => ({
      queryKey: ['request', 'req-payload-1'],
      queryFn: () => getRequest('req-payload-1')
    }));
    return mount(RequestTimeline, { target, props: { detail }, context: getAllContexts() });
  });
  onTestFinished(() => unmount(component));

  await eventually(() => {
    expect(target.textContent).toContain('Locally retained');
    expect(target.textContent).toContain('Load captured payload');
  });
  expect(payloadFetches).toBe(0);

  clickButton(target, 'Load captured payload');
  await eventually(() => {
    expect(payloadFetches).toBe(1);
    expect(target.textContent).toContain('Access recorded in audit log');
    expect(target.textContent).toContain('You are helpful.');
    expect(target.textContent).toContain('Refund [REDACTED_EMAIL]');
    expect(target.textContent).toContain('Refund issued.');
    expect(target.textContent).toContain('Tool calls (1)');
    const blocks = target.querySelectorAll('pre[role="region"][tabindex="0"]');
    expect([...blocks].map((node) => node.getAttribute('aria-label'))).toEqual([
      'system message 1',
      'user message 2',
      'Captured output',
      'Captured tool calls'
    ]);
  });

  const rawRadio = [...target.querySelectorAll<HTMLInputElement>('input[type="radio"]')].find(
    (input) => input.value === 'raw'
  );
  expect(rawRadio).toBeDefined();
  rawRadio!.checked = true;
  rawRadio!.dispatchEvent(new Event('change', { bubbles: true }));
  await eventually(() => {
    expect(
      target.querySelector('pre[role="region"][tabindex="0"][aria-label="Captured payload JSON"]')?.textContent
    ).toContain('"issue_refund"');
  });
});

it('shows permission notice without fetching payload when caller lacks read_payloads', async () => {
  let payloadFetches = 0;
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/requests/req-payload-2') {
        return json({
          id: 'req-payload-2',
          route: 'chat-prod',
          operation: 'generation',
          surface: 'openai',
          runtime_generation_id: 'gen-1',
          started_at: '2026-12-24T00:00:00Z',
          payload_captured: true,
          local_payload_available: true,
          local_payload_expires_at: '2026-12-25T00:00:00Z',
          attempts: [],
          feedback: []
        });
      }
      if (path === '/api/v1/requests/req-payload-2/payload') {
        payloadFetches += 1;
        return json({}, 403);
      }
      return json({ items: [] });
    },
    ['read', 'usage']
  );

  const { target, value: component } = mountState(({ target }) => {
    const detail = createQuery(() => ({
      queryKey: ['request', 'req-payload-2'],
      queryFn: () => getRequest('req-payload-2')
    }));
    return mount(RequestTimeline, { target, props: { detail }, context: getAllContexts() });
  });
  onTestFinished(() => unmount(component));

  await eventually(() => {
    expect(target.textContent).toContain('Read captured request payloads');
    expect(target.textContent).not.toContain('read_payloads');
  });
  expect(payloadFetches).toBe(0);
});

it('renders an exhausted cost budget as a polite status callout without raw .inline-problem', async () => {
  serve(() => json({ id: 'req-budget', budget_boundary: 'project_monthly', attempts: [] }), ['read', 'usage']);
  const { target, value: component } = mountState(({ target }) => {
    const detail = createQuery(() => ({
      queryKey: ['request', 'budget-boundary'],
      queryFn: () => getRequest('req-budget')
    }));
    return mount(RequestTimeline, { target, props: { detail }, context: getAllContexts() });
  });
  onTestFinished(() => unmount(component));

  await eventually(() => {
    const status = target.querySelector<HTMLElement>('[role="status"]');
    expect(status).not.toBeNull();
    expect(status!.getAttribute('aria-live')).toBe('polite');
    expect(status!.classList.contains('inline-problem')).toBe(false);
    expect(status!.textContent).toContain('Cost budget exhausted:');
  });
});
