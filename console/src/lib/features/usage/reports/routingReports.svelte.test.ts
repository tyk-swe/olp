import { expect, it, onTestFinished, vi } from 'vitest';
import { flushSync, tick } from 'svelte';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import CostCalculator from '#lib/features/usage/calculator/CostCalculator.svelte';
import RoutingReportsPage from './RoutingReportsPage.svelte';
import UsagePage from './UsagePage.svelte';
import UsageSpendComparison from './UsageSpendComparison.svelte';
import { usageCompleteness } from '#lib/features/usage/test/fixtures.js';

const goto = vi.hoisted(() => vi.fn<(destination: string) => void>());
vi.mock('$app/navigation', () => ({ goto }));
vi.mock('$app/state', () => ({
  page: { url: new URL('http://console.test/usage?start=2026-10-01T00:00:00Z&end=2026-10-02T00:00:00Z&route=example') }
}));

it('applies the exact last 24 hours across the repeated local hour', async () => {
  vi.useFakeTimers({ toFake: ['Date'] });
  onTestFinished(() => {
    vi.useRealTimers();
  });
  vi.setSystemTime(new Date('2026-11-01T06:30:42.117Z'));
  serve(() => new Promise(() => {}), ['read', 'usage']);
  const { target } = mountWithState(UsagePage, {}, { attach: true });
  clickButton(target, 'Last 24h');
  await tick();
  const query = new URL(goto.mock.calls.at(-1)?.[0] ?? '', 'http://console.test').searchParams;
  expect(query.get('start')).toBe('2026-10-31T06:30:42.117Z');
  expect(query.get('end')).toBe('2026-11-01T06:30:42.117Z');
  expect(query.get('route')).toBe('example');
});

it('keeps the Refresh button busy until enabled telemetry and cache queries finish fetching', async () => {
  let resolveTelemetry!: (response: Response) => void;
  let resolveBreakdown!: (response: Response) => void;
  let resolveCache!: (response: Response) => void;

  const summary = {
    request_count: 10,
    input_tokens: '100',
    output_tokens: '50',
    cached_input_tokens: '0',
    cache_write_input_tokens: '0',
    cache_write_5m_input_tokens: '0',
    cache_write_1h_input_tokens: '0',
    audio_input_tokens: '0',
    cached_audio_input_tokens: '0',
    audio_output_tokens: '0',
    image_input_tokens: '0',
    cached_image_input_tokens: '0',
    image_output_tokens: '0',
    media_units: '0',
    allocated_commitment: '0',
    charge: '1.00',
    estimated_cost: '1.00',
    currency: 'USD',
    uncharged_attempt_count: 0,
    unpriced_count: 0,
    incomplete_count: 0,
    complete: true,
    estimated_attempt_count: 0,
    estimated_input_tokens: '0',
    reported_input_tokens: '0',
    coverage: { approximate: false, range_complete: true, excluded_partial_aggregate_boundaries: 0 },
    request_metadata_gap_events: 0,
    uncertain_request_metadata_gap_count: 0,
    request_metadata_consumer: { state: 'healthy', lag_events: 0, pending_events: 0 }
  };

  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/usage/summary') return json(summary);
      if (path === '/api/v1/usage/timeseries') return json({ items: [] });
      if (path === '/api/v1/usage/breakdown') return json({ items: [] });
      if (path === '/api/v1/usage/unpriced-breakdown') return json({ items: [] });
      if (path === '/api/v1/routes') return json({ items: [] });
      if (path === '/api/v1/usage/telemetry') {
        return new Promise<Response>((resolve) => {
          resolveTelemetry = resolve;
        });
      }
      if (path === '/api/v1/usage/telemetry/breakdown') {
        return new Promise<Response>((resolve) => {
          resolveBreakdown = resolve;
        });
      }
      if (path === '/api/v1/cache/statistics') {
        return new Promise<Response>((resolve) => {
          resolveCache = resolve;
        });
      }
      return json({ items: [] });
    },
    ['read', 'usage']
  );

  const { target } = mountWithState(UsagePage, {}, { attach: true });
  const refreshButton = () =>
    [...target.querySelectorAll('button')].find((btn) => btn.textContent?.trim() === 'Refresh');

  // Core usage loads, but secondary telemetry and cache queries are still pending
  await eventually(() => expect(target.textContent).toContain('$1.00'));
  expect(refreshButton()?.getAttribute('aria-busy')).toBe('true');

  resolveTelemetry(
    json({
      summary: {
        request_count: 10,
        error_count: 0,
        error_rate: 0,
        mean_latency_ms: 100,
        p50_latency_ms: 90,
        p95_latency_ms: 180,
        p95_ttft_ms: 40,
        mean_output_tps: 50
      },
      items: [],
      coverage: { range_complete: true, retention_days: 30, retained_since: '2026-09-01T00:00:00Z' }
    })
  );
  await eventually(() => expect(target.textContent).toContain('180 ms'));
  expect(refreshButton()?.getAttribute('aria-busy')).toBe('true');

  resolveBreakdown(
    json({ items: [], coverage: { range_complete: true, retention_days: 30, retained_since: '2026-09-01T00:00:00Z' } })
  );
  await tick();
  expect(refreshButton()?.getAttribute('aria-busy')).toBe('true');

  resolveCache(
    json({
      configured: false,
      requests: 0,
      exact_hits: 0,
      semantic_hits: 0,
      hits: 0,
      misses: 0,
      bypasses: 0,
      hit_rate: 0,
      avoided_costs: []
    })
  );
  await eventually(() => expect(refreshButton()?.getAttribute('aria-busy')).toBeNull());
});

const quoteTable = (quoted: (body: unknown) => void) => ({
  'GET /api/v1/auth/capabilities': { local_login_enabled: true, oidc_login_enabled: false },
  'GET /api/v1/providers': { items: [{ id: 'connection', name: 'Primary connection' }] },
  'POST /api/v1/pricing/quote': async (request: Request) => {
    quoted(await request.json());
    return problem(422, 'Quote unavailable');
  }
});

const savingsRow = () => ({
  route: 'route',
  selector: 'cost',
  attempts: 5,
  compared_attempts: 0,
  estimated_cost: '0',
  baseline_cost: '0',
  savings: '0'
});

it('keeps the shown routing rows while changed filters are loading', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.searchParams.has('route')) return new Promise(() => {});
      return json({ currency: null, items: url.pathname.endsWith('selector-savings') ? [savingsRow()] : [] });
    },
    ['read', 'usage']
  );
  const { target } = mountWithState(RoutingReportsPage);
  const row = () => target.querySelector('tbody tr')?.textContent;
  await eventually(() => expect(row()).toContain('0 / 5'));
  setFieldValue(target.querySelectorAll('input')[2], 'chosen-route');
  submitForm(target);
  await eventually(() => expect(target.querySelector('[aria-busy="true"]')).not.toBeNull());
  expect(row()).toContain('0 / 5');
});

it('formats routing savings headings, selector labels, currency amounts, and shadow measurements', async () => {
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path.endsWith('selector-savings')) {
        return json({
          currency: 'USD',
          items: [
            {
              route: 'chat-default',
              selector: 'lowest_cost',
              attempts: 1200,
              compared_attempts: 1000,
              estimated_cost: '12.34',
              baseline_cost: '20.5',
              savings: '8.16'
            }
          ]
        });
      }
      if (path.endsWith('shadow-experiments')) {
        return json({
          currency: 'USD',
          items: [
            {
              route: 'chat-default',
              provider_id: 'prov-1',
              upstream_model: 'gpt-4o',
              pairs: 1500,
              primary: {
                successes: 1490,
                mean_latency_ms: 1234.6,
                mean_first_byte_ms: 250.2,
                input_tokens: '125000',
                output_tokens: '42000',
                estimated_cost: '18.5',
                unpriced_requests: 0
              },
              shadow: {
                successes: 1480,
                mean_latency_ms: null,
                mean_first_byte_ms: 300,
                input_tokens: '125000',
                output_tokens: '41500',
                estimated_cost: '9.25',
                unpriced_requests: 12
              }
            }
          ]
        });
      }
      return json({ items: [] });
    },
    ['read', 'usage']
  );

  const { target } = mountWithState(RoutingReportsPage);
  await eventually(() => expect(target.textContent).toContain('$12.34'));

  expect(target.querySelector('#selector-savings')?.textContent?.trim()).toBe('Routing savings');
  const savingsCells = [...target.querySelectorAll('table')[0].querySelectorAll('tbody td')].map((cell) =>
    cell.textContent?.trim()
  );
  expect(savingsCells).toEqual(['chat-default', 'Lowest cost', '1,000 / 1,200', '$12.34', '$20.50', '$8.16']);

  const shadowText = target.querySelectorAll('table')[1].textContent ?? '';
  expect(shadowText).toContain('1,490');
  expect(shadowText).toContain('1,235');
  expect(shadowText).toContain('125,000');
  expect(shadowText).toContain('$18.50');
  expect(shadowText).toContain('$9.25');
  expect(shadowText).toContain('Unavailable');
});

it.each([
  ['Input tokens', '12.5'],
  ['Output tokens', '-1'],
  ['Tool calls', '0']
])('does not silently change %s when quoting usage', async (field, value) => {
  const quoted = vi.fn();
  serve(routes(quoteTable(quoted)), ['read', 'usage']);
  const { target } = mountWithState(CostCalculator, {}, { attach: true });
  await eventually(() => findControl(target, 'Usage').click());
  await eventually(() => expect(target.textContent).toContain('Primary connection'));
  setFieldValue(findControl(target, 'Model'), 'model');
  if (field === 'Tool calls') {
    target.querySelector('summary')!.click();
    clickButton(target, 'Add tool call');
    setFieldValue(findControl(target, 'Tool name'), 'search');
    setFieldValue(findControl(target, 'Calls'), value);
  } else {
    setFieldValue(findControl(target, field), value);
  }
  submitForm(target);
  await eventually(() => expect(target.querySelector('[role="alert"]')?.textContent).toContain(field));
  expect(quoted).not.toHaveBeenCalled();
});

it('quotes the total calls across rows with the same tool name', async () => {
  const quoted = vi.fn();
  serve(routes(quoteTable(quoted)), ['read', 'usage']);
  const { target } = mountWithState(CostCalculator, {}, { attach: true });
  await eventually(() => findControl(target, 'Usage').click());
  await eventually(() => expect(target.textContent).toContain('Primary connection'));
  setFieldValue(findControl(target, 'Model'), 'model');
  target.querySelector('summary')!.click();
  const rows = [
    ['search', '2'],
    [' search ', '3'],
    ['embed', '']
  ];
  const labeledInputs = (label: string) =>
    [...target.querySelectorAll('label')]
      .filter((item) => item.textContent?.trim() === label)
      .map((item) => item.control)
      .filter((control): control is HTMLInputElement => control instanceof HTMLInputElement);
  for (const [index, [name, count]] of rows.entries()) {
    clickButton(target, 'Add tool call');
    setFieldValue(labeledInputs('Tool name')[index], name);
    setFieldValue(labeledInputs('Calls')[index], count);
  }
  submitForm(target);
  await eventually(() =>
    expect(quoted).toHaveBeenCalledWith(expect.objectContaining({ usage: { tool_calls: { search: 5, embed: 1 } } }))
  );
});

const unavailable = () => json({ title: 'Service Unavailable', status: 503, detail: 'Usage is unavailable.' }, 503);

it('compares spend only when asked and retries a failed comparison', async () => {
  let reachable = false;
  const period = {
    start: '2026-10-01T00:00:00Z',
    end: '2026-10-08T00:00:00Z',
    subtotals: [],
    completeness: usageCompleteness({ request_count: 0, priced_count: 0 })
  };
  serve(
    (request) => {
      if (new URL(request.url).pathname === '/api/v1/project-memberships')
        return json({ items: [{ id: 'atlas', name: 'Atlas', role: 'manager' }] });
      return reachable
        ? json({ status: 'no_priced_usage', currency: null, previous: period, current: period, items: [] })
        : unavailable();
    },
    ['read', 'usage']
  );
  const { target } = mountWithState(UsageSpendComparison, { filters: { start: period.start, end: period.end } });
  expect(target.textContent).toContain('From (UTC)');
  expect(target.textContent).toContain('To (UTC, exclusive)');
  expect(target.textContent).toContain('closed UTC calendar days');
  expect(target.textContent).toContain('local-time Usage filters');
  await eventually(() => expect(target.querySelector('option[value="atlas"]')).not.toBeNull());
  expect(target.querySelector('[role="status"], [role="alert"]')).toBeNull();

  setFieldValue(target.querySelector('select')!, 'atlas');
  submitForm(target);
  await eventually(() =>
    expect(target.querySelector('[role="alert"]')?.textContent).toContain('Usage is unavailable.')
  );
  reachable = true;
  clickButton(target, 'Try again');
  await eventually(() => expect(target.textContent).toMatch(/Comparing estimated cost for\s+Atlas/));
  expect(target.querySelector('[role="alert"]')).toBeNull();
});

const shadowComparison = (provider_id: string) => ({
  route: 'chat-default',
  provider_id,
  upstream_model: 'claude-sonnet',
  pairs: 12,
  primary: {
    successes: 12,
    mean_latency_ms: 420,
    mean_first_byte_ms: 110,
    input_tokens: 1200,
    output_tokens: 600,
    estimated_cost: '0.12',
    unpriced_requests: 0
  },
  shadow: {
    successes: 12,
    mean_latency_ms: 390,
    mean_first_byte_ms: 95,
    input_tokens: 1200,
    output_tokens: 610,
    estimated_cost: '0.10',
    unpriced_requests: 0
  }
});

it('resolves provider names in shadow comparison headers and falls back cleanly when missing or unauthorized', async () => {
  const knownProviderID = '44444444-4444-4444-8444-444444444444';
  const missingProviderID = '55555555-5555-4555-8555-555555555555';

  serve(
    routes({
      'GET /api/v1/providers': { items: [{ id: knownProviderID, name: 'Anthropic Shadow' }] },
      'GET /api/v1/usage/selector-savings': { currency: 'USD', items: [] },
      'GET /api/v1/usage/shadow-experiments': {
        currency: 'USD',
        items: [shadowComparison(knownProviderID), shadowComparison(missingProviderID)]
      }
    }),
    ['read', 'usage']
  );

  const { target } = mountWithState(RoutingReportsPage);
  await eventually(() => expect(target.textContent).toContain('Anthropic Shadow'));
  const inlineProvider = target.querySelector('.entity-name.is-inline');
  expect(inlineProvider?.getAttribute('title')).toBeNull();
  const providerTrigger = inlineProvider?.querySelector<HTMLButtonElement>('button[type="button"]');
  expect(providerTrigger?.textContent?.trim()).toBe('Anthropic Shadow');
  flushSync(() => providerTrigger!.click());
  const providerPanel = inlineProvider?.querySelector(`#${providerTrigger!.getAttribute('aria-controls')}`);
  expect(providerPanel?.textContent).toContain(knownProviderID);
  expect(target.querySelector('code.entity-name-fallback')?.textContent).toBe(missingProviderID);

  // When the role has usage permission without provider read permission, do not call /api/v1/providers
  const seenPaths: string[] = [];
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      seenPaths.push(path);
      if (path === '/api/v1/usage/shadow-experiments') {
        return json({ currency: 'USD', items: [shadowComparison(knownProviderID)] });
      }
      return json({ currency: 'USD', items: [] });
    },
    ['usage']
  );

  const unauthorized = mountWithState(RoutingReportsPage);
  await eventually(() => expect(unauthorized.target.textContent).toContain(knownProviderID));
  expect(seenPaths).not.toContain('/api/v1/providers');
});
