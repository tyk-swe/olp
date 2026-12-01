import type { QueryClient } from '@tanstack/svelte-query';
import { expect, it, onTestFinished, vi } from 'vitest';
import {
  flushSync,
  getAllContexts,
  mount,
  unmount,
  type Component
} from 'svelte';
import { json, serve } from '#lib/session/test/transport.js';
import { formatBudget, formatDate } from '#lib/format.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton,
  findControl,
  mountState,
  mountWithState,
  setFieldValue,
  submitForm
} from '#test/mount.js';
import CostCalculator from './CostCalculator.svelte';
import ReconciliationPanel from './ReconciliationPanel.svelte';
import type { ReconciliationReport } from './reconciliation.js';
import RoutingReportsPage from './RoutingReportsPage.svelte';
import UnpricedBreakdown from './UnpricedBreakdown.svelte';
import UsageDetails from './UsageDetails.svelte';
import UsageSpendComparison from './UsageSpendComparison.svelte';

it('shows effective key allowances and the state and reset of a weekly cap', () => {
  const target = document.createElement('div');
  const currency = 'USD';
  const daily = {
    accrued: '15',
    limit: '10',
    effective_limit: '20',
    window_ends_at: '2026-05-02T00:00:00Z'
  };
  const weekly = {
    accrued: '15',
    limit: '15',
    window_ends_at: '2026-05-04T00:00:00Z'
  };
  const monthly = {
    accrued: '15',
    limit: '10',
    effective_limit: '25',
    window_ends_at: '2026-06-01T00:00:00Z'
  };
  const component = mount(UsageDetails, {
    target,
    props: {
      apiKey: {
        id: 'key',
        name: 'Budgeted key',
        budget: { daily, weekly, monthly, unpriced_attempts: 0 }
      },
      summary: { currency },
      completeness: {
        complete: true,
        coverage: {
          approximate: false,
          range_complete: true,
          excluded_partial_aggregate_boundaries: 0
        },
        request_count: 1,
        priced_count: 1,
        unpriced_count: 0,
        incomplete_count: 0,
        request_metadata_gap_events: 0,
        uncertain_request_metadata_gap_count: 0,
        request_metadata_consumer: {
          state: 'healthy',
          lag_events: 0,
          pending_events: 0
        }
      }
    }
  });
  onTestFinished(() => unmount(component));
  flushSync();
  const window = (name: string) =>
    [
      ...target.querySelectorAll('[aria-label="Filtered API key budget"] p')
    ].find((label) => label.textContent === `${name} accrued / limit`)
      ?.parentElement;

  for (const [name, amounts] of [
    ['Daily', daily],
    ['Monthly', monthly]
  ] as const) {
    expect(window(name)?.textContent).toContain(
      `${formatBudget(amounts.accrued, currency)} / ${formatBudget(amounts.effective_limit, currency)}`
    );
    expect(window(name)?.textContent).not.toContain(
      'Requests with this key are refused'
    );
  }
  expect(window('Weekly')?.textContent).toContain(
    `${formatBudget(weekly.accrued, currency)} / ${formatBudget(weekly.limit, currency)}`
  );
  expect(window('Weekly')?.textContent).toContain(
    `Window ends ${formatDate(weekly.window_ends_at)}`
  );
  expect(window('Weekly')?.textContent).toContain(
    'Requests with this key are refused'
  );
});

it('applies the same supported filters to both reports and distinguishes missing prices from zero savings', async () => {
  const queries = vi.fn<(path: string, query: URLSearchParams) => void>();
  serve(
    (request) => {
      const url = new URL(request.url);
      queries(url.pathname, url.searchParams);
      return json({
        currency: null,
        items: url.pathname.endsWith('selector-savings')
          ? [
              {
                route: 'route',
                selector: 'cost',
                attempts: 5,
                compared_attempts: 0,
                estimated_cost: '0',
                baseline_cost: '0',
                savings: '0'
              }
            ]
          : []
      });
    },
    ['read', 'usage']
  );
  const { target } = mountWithState(RoutingReportsPage);
  await eventually(() =>
    expect(target.querySelector('tbody tr')?.textContent).toContain('0 / 5')
  );
  expect(target.querySelector('tbody tr')?.textContent).toContain(
    'Unavailable'
  );
  const fields = target.querySelectorAll('input');
  fields[2].value = 'chosen-route';
  fields[2].dispatchEvent(new Event('input', { bubbles: true }));
  fields[3].value = 'chosen-project';
  fields[3].dispatchEvent(new Event('input', { bubbles: true }));
  flushSync();
  target
    .querySelector('form')
    ?.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
  await eventually(() => {
    const applied = queries.mock.calls.filter(
      ([, query]) => query.get('route') === 'chosen-route'
    );
    expect(new Set(applied.map(([path]) => path))).toEqual(
      new Set([
        '/api/v1/usage/selector-savings',
        '/api/v1/usage/shadow-experiments'
      ])
    );
    for (const [, query] of applied) {
      expect(query.get('project_id')).toBe('chosen-project');
      expect(new Date(query.get('start') ?? '').getTime()).toBeLessThan(
        new Date(query.get('end') ?? '').getTime()
      );
    }
  });
});

it('keeps the shown routing rows while changed filters are loading', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.searchParams.has('route')) return new Promise(() => {});
      return json({
        currency: null,
        items: url.pathname.endsWith('selector-savings')
          ? [
              {
                route: 'route',
                selector: 'cost',
                attempts: 5,
                compared_attempts: 0,
                estimated_cost: '0',
                baseline_cost: '0',
                savings: '0'
              }
            ]
          : []
      });
    },
    ['read', 'usage']
  );
  const { target } = mountWithState(RoutingReportsPage);
  const row = () => target.querySelector('tbody tr')?.textContent;
  await eventually(() => expect(row()).toContain('0 / 5'));
  setFieldValue(target.querySelectorAll('input')[2], 'chosen-route');
  submitForm(target);
  await eventually(() =>
    expect(target.querySelector('[aria-busy="true"]')).not.toBeNull()
  );
  expect(row()).toContain('0 / 5');
});

it('shows the invoice currencies when a mixed-currency day has no total', async () => {
  const day = '2026-10-10';
  const end = '2026-10-11';
  const report: ReconciliationReport = {
    start: day,
    end,
    currency: 'USD',
    totals: [],
    items: [
      {
        provider_id: 'connection',
        day,
        attributed_cost: '42',
        invoiced_cost: null,
        invoiced_currency: 'EUR,USD',
        capture_rate: null,
        capture_rate_unavailable_reason: 'currency_mismatch',
        priced_attempts: 1,
        unpriced_attempts: 0,
        incomplete_attempts: 0,
        unpriced_share: '0',
        excluded_caller_attempts: 0,
        provisional: false,
        import: null
      }
    ]
  };
  serve(
    (request) =>
      json(
        new URL(request.url).pathname === '/api/v1/usage/reconciliation'
          ? report
          : { items: [] }
      ),
    ['read', 'usage']
  );
  const { target } = mountWithState(ReconciliationPanel, {
    start: `${day}T00:00:00Z`,
    end: `${end}T00:00:00Z`
  });
  await eventually(() => {
    const invoice = target.querySelector('tbody td:nth-child(3)');
    expect(invoice?.textContent).toBe('Multiple currencies (EUR, USD)');
  });
});

it('names providers on reconciliation and unpriced attempts from the list the calculator loaded', async () => {
  const listing = vi
    .fn<() => Response | Promise<Response>>(() => new Promise(() => {}))
    .mockReturnValueOnce(
      json({ items: [{ id: 'connection', name: 'Primary connection' }] })
    );
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/providers') return listing();
      if (path === '/api/v1/auth/capabilities')
        return json({ local_login_enabled: true, oidc_login_enabled: false });
      if (path === '/api/v1/usage/reconciliation')
        return json({
          currency: 'USD',
          totals: [],
          items: [
            {
              provider_id: 'connection',
              day: '2026-10-10',
              attributed_cost: '42',
              provisional: false
            }
          ]
        });
      if (path === '/api/v1/usage/unpriced-breakdown')
        return json({
          items: [
            {
              provider_id: 'connection',
              model: 'model',
              operation: 'generation',
              cause: 'no_applicable_price',
              attempt_count: 1
            }
          ]
        });
      return json({ items: [] });
    },
    ['read', 'usage']
  );
  const { value: open } = mountState(
    ({ target }) => {
      const context = getAllContexts();
      return <Props extends Record<string, unknown>>(
        component: Component<Props>,
        props: Props
      ) => {
        const screen = target.appendChild(document.createElement('div'));
        const mounted = mount(component, { target: screen, context, props });
        onTestFinished(() => unmount(mounted));
        return screen;
      };
    },
    { attach: true }
  );
  const calculator = open(CostCalculator, {});
  await eventually(() => findControl(calculator, 'Usage').click());
  await eventually(() =>
    expect(calculator.textContent).toContain('Primary connection')
  );
  const range = {
    start: '2026-10-10T00:00:00Z',
    end: '2026-10-11T00:00:00Z'
  };
  const reconciliation = open(ReconciliationPanel, range);
  const unpriced = open(UnpricedBreakdown, { filters: range });
  await eventually(() => {
    expect(reconciliation.textContent).toContain('Primary connection');
    expect(unpriced.textContent).toContain('Primary connection');
  });
});

it('quotes the total calls across rows with the same tool name', async () => {
  const quoted = vi.fn();
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/auth/capabilities')
        return json({ local_login_enabled: true, oidc_login_enabled: false });
      if (path === '/api/v1/providers')
        return json({
          items: [{ id: 'connection', name: 'Primary connection' }]
        });
      if (path === '/api/v1/pricing/quote' && request.method === 'POST') {
        quoted(await request.json());
        return json({ title: 'Quote unavailable', status: 422 }, 422);
      }
      return json({ items: [] });
    },
    ['read', 'usage']
  );
  const { target } = mountWithState(CostCalculator, {}, { attach: true });
  await eventually(() => findControl(target, 'Usage').click());
  await eventually(() =>
    expect(target.textContent).toContain('Primary connection')
  );
  setFieldValue(findControl(target, 'Model'), 'model');
  target.querySelector('summary')!.click();
  const rows = [
    ['search', '2'],
    [' search ', '3'],
    ['embed', '']
  ];
  for (const [index, [name, count]] of rows.entries()) {
    clickButton(target, 'Add tool call');
    setFieldValue(
      target.querySelectorAll<HTMLInputElement>(
        'input[aria-label="Tool name"]'
      )[index],
      name
    );
    setFieldValue(
      target.querySelectorAll<HTMLInputElement>('input[aria-label="Calls"]')[
        index
      ],
      count
    );
  }
  submitForm(target);
  await eventually(() =>
    expect(quoted).toHaveBeenCalledWith(
      expect.objectContaining({
        usage: { tool_calls: { search: 5, embed: 1 } }
      })
    )
  );
});

it('quotes each usage field under its own name and refuses shares that exceed their totals', async () => {
  const quoted = vi.fn();
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/auth/capabilities')
        return json({ local_login_enabled: true, oidc_login_enabled: false });
      if (path === '/api/v1/providers')
        return json({
          items: [{ id: 'connection', name: 'Primary connection' }]
        });
      if (path === '/api/v1/projects')
        return json({ title: 'Forbidden', status: 403 }, 403);
      if (path === '/api/v1/project-memberships')
        return json({
          items: [{ id: 'billing', name: 'Billing project', role: 'member' }]
        });
      if (path === '/api/v1/pricing/quote' && request.method === 'POST') {
        quoted(await request.json());
        return json({ title: 'Quote unavailable', status: 422 }, 422);
      }
      return json({ items: [] });
    },
    ['read', 'usage']
  );
  const { target } = mountWithState(CostCalculator, {}, { attach: true });
  await eventually(() => findControl(target, 'Usage').click());
  await eventually(() => {
    expect(target.textContent).toContain('Primary connection');
    expect(target.textContent).toContain('Billing project');
  });
  target.querySelector('summary')!.click();
  const counts = {
    'Input tokens': '1000',
    'Output tokens': '900',
    'Cached input tokens': '400',
    'Cache write tokens': '200',
    '5-minute cache writes': '90',
    '1-hour cache writes': '80',
    'Audio input tokens': '100',
    'Cached audio input tokens': '40',
    'Audio output tokens': '70',
    'Image input tokens': '60',
    'Cached image input tokens': '30',
    'Image output tokens': '50'
  };
  const select = (option: string) =>
    [...target.querySelectorAll('select')].find((item) =>
      [...item.options].some(({ value }) => value === option)
    )!;
  setFieldValue(findControl(target, 'Model'), ' model ');
  setFieldValue(select('embeddings'), 'embeddings');
  setFieldValue(select('billing'), 'billing');
  for (const [label, value] of Object.entries(counts))
    setFieldValue(findControl(target, label), value);
  setFieldValue(findControl(target, 'Media units'), ' 1.5 ');
  setFieldValue(findControl(target, 'Started at'), '2026-01-02T03:04');
  findControl(target, 'Batch discount applies').click();
  findControl(target, 'Successful attempt').click();
  const alert = () => target.querySelector('[role="alert"]')?.textContent;
  submitForm(target);
  await eventually(() => expect(alert()).toContain('Quote unavailable'));
  expect(quoted).toHaveBeenLastCalledWith({
    provider_id: 'connection',
    model: 'model',
    operation: 'embeddings',
    usage: {
      input_tokens: 1000,
      output_tokens: 900,
      cached_input_tokens: 400,
      cache_write_input_tokens: 200,
      cache_write_5m_input_tokens: 90,
      cache_write_1h_input_tokens: 80,
      audio_input_tokens: 100,
      cached_audio_input_tokens: 40,
      audio_output_tokens: 70,
      image_input_tokens: 60,
      cached_image_input_tokens: 30,
      image_output_tokens: 50,
      media_units: '1.5',
      batch: true
    },
    started_at: new Date('2026-01-02T03:04').toISOString(),
    successful: false,
    project_id: 'billing'
  });

  const oversized: [keyof typeof counts, string][] = [
    ['Input tokens', '689'],
    ['Output tokens', '119'],
    ['Cached audio input tokens', '101'],
    ['Cached image input tokens', '61'],
    ['Cached input tokens', '69'],
    ['1-hour cache writes', '111']
  ];
  for (const [label, value] of oversized) {
    const sent = quoted.mock.calls.length;
    setFieldValue(findControl(target, label), value);
    submitForm(target);
    await eventually(() =>
      expect(alert()).toContain(
        'Token shares must fit inside the input and output totals.'
      )
    );
    expect(quoted).toHaveBeenCalledTimes(sent);
    setFieldValue(findControl(target, label), counts[label]);
    submitForm(target);
    await eventually(() => expect(alert()).toContain('Quote unavailable'));
    expect(quoted).toHaveBeenCalledTimes(sent + 1);
  }
});

const unavailable = () =>
  json(
    {
      title: 'Service Unavailable',
      status: 503,
      detail: 'Usage is unavailable.'
    },
    503
  );
const withoutRetries = {
  configureClient: (client: QueryClient) =>
    client.setDefaultOptions({ queries: { retry: false } })
};

it('retries failed reconciliation and unpriced reports and says when they are empty', async () => {
  let reachable = false;
  serve(
    () => (reachable ? json({ items: [], totals: [] }) : unavailable()),
    ['read', 'usage']
  );
  const range = {
    start: '2026-10-10T00:00:00Z',
    end: '2026-10-11T00:00:00Z'
  };
  const { target: reconciliation } = mountWithState(
    ReconciliationPanel,
    range,
    withoutRetries
  );
  const { target: unpriced } = mountWithState(
    UnpricedBreakdown,
    { filters: range },
    withoutRetries
  );
  await eventually(() => {
    expect(
      reconciliation.querySelector('[role="alert"]')?.textContent
    ).toContain('The reconciliation report is unavailable.');
    expect(unpriced.querySelector('[role="alert"]')?.textContent).toContain(
      'Usage is unavailable.'
    );
  });

  reachable = true;
  clickButton(reconciliation, 'Retry');
  clickButton(unpriced, 'Retry');
  await eventually(() => {
    expect(reconciliation.textContent).toContain('Configure a billing import');
    expect(unpriced.textContent).toContain(
      'No unpriced attempts in this time range.'
    );
  });
  expect(reconciliation.querySelector('[role="alert"], table')).toBeNull();
  expect(unpriced.querySelector('[role="alert"], table')).toBeNull();
});

it('compares spend only when asked and retries a failed comparison', async () => {
  let reachable = false;
  const period = {
    start: '2026-10-01T00:00:00Z',
    end: '2026-10-08T00:00:00Z',
    subtotals: [],
    completeness: {
      complete: true,
      coverage: {
        approximate: false,
        range_complete: true,
        excluded_partial_aggregate_boundaries: 0
      },
      request_count: 0,
      priced_count: 0,
      unpriced_count: 0,
      incomplete_count: 0,
      request_metadata_gap_events: 0,
      uncertain_request_metadata_gap_count: 0,
      request_metadata_consumer: {
        state: 'healthy',
        lag_events: 0,
        pending_events: 0
      }
    }
  };
  serve(
    (request) => {
      if (new URL(request.url).pathname === '/api/v1/project-memberships')
        return json({
          items: [{ id: 'atlas', name: 'Atlas', role: 'manager' }]
        });
      return reachable
        ? json({
            status: 'no_priced_usage',
            currency: null,
            previous: period,
            current: period,
            items: []
          })
        : unavailable();
    },
    ['read', 'usage']
  );
  const { target } = mountWithState(
    UsageSpendComparison,
    { filters: { start: period.start, end: period.end } },
    withoutRetries
  );
  await eventually(() =>
    expect(target.querySelector('option[value="atlas"]')).not.toBeNull()
  );
  expect(target.querySelector('[role="status"], [role="alert"]')).toBeNull();

  setFieldValue(target.querySelector('select')!, 'atlas');
  submitForm(target);
  await eventually(() =>
    expect(target.querySelector('[role="alert"]')?.textContent).toContain(
      'Usage is unavailable.'
    )
  );
  reachable = true;
  clickButton(target, 'Try again');
  await eventually(() =>
    expect(target.textContent).toMatch(/Comparing estimated cost for\s+Atlas/)
  );
  expect(target.querySelector('[role="alert"]')).toBeNull();
});
