import { expect, it, vi } from 'vitest';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import CostCalculator from './CostCalculator.svelte';

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const activeRoutes = {
  items: [
    { id: 'route-1', slug: 'chat-default', state: 'active' },
    { id: 'route-2', slug: 'chat-fast', state: 'active' }
  ]
};

const providersList = {
  items: [
    { id: 'prov-1', name: 'Primary connection' },
    { id: 'prov-2', name: 'Backup connection' }
  ]
};

const projectsList = { items: [{ id: 'proj-1', name: 'Atlas', role: 'manager' }] };

const simulationDecision = [
  {
    target_id: 'target-1',
    provider_id: 'prov-1',
    upstream_model: 'gpt-4o',
    eligible: true,
    priority: 1,
    strategy: 'priority',
    estimated_cost: { minimum: '0.01', maximum: '0.05', currency: 'USD' }
  }
];

const pricingQuote = {
  cost: '0.025',
  currency: 'USD',
  list_cost: '0.030',
  charge: '0.025',
  components: ['input_tokens', 'output_tokens'],
  complete: true
};

it('shows a loading skeleton and disables Simulate while routes are pending', () => {
  serve(() => new Promise(() => {}), ['read', 'usage']);
  const { target } = mountWithState(CostCalculator, {}, { attach: true });

  expect(target.querySelector('.skeleton[role="status"]')?.textContent).toContain('Loading routes');
  expect(findButton(target, 'Simulate')?.disabled).toBe(true);
});

it('shows QueryError with Retry and disables Simulate when routes fail, then recovers on Retry', async () => {
  let routesReachable = false;
  serve(
    routes({
      'GET /api/v1/routes': () => (routesReachable ? activeRoutes : problem(503, 'Routes unavailable')),
      'GET /api/v1/providers': providersList,
      'GET /api/v1/project-memberships': projectsList
    }),
    ['read', 'usage']
  );

  const { target } = mountWithState(CostCalculator, {}, { attach: true });
  await eventually(() => expect(target.textContent).toContain('Routes unavailable'));
  expect(findButton(target, 'Simulate')?.disabled).toBe(true);
  expect(findButton(target, 'Retry')).toBeDefined();

  routesReachable = true;
  clickButton(target, 'Retry');
  await eventually(() => expect(findButton(target, 'Simulate')?.disabled).toBe(false));
  expect(target.textContent).not.toContain('Routes unavailable');
  expect(target.querySelector<HTMLSelectElement>('form.route-form select')?.value).toBe('chat-default');
});

it('shows a loading skeleton and disables Quote while providers are pending in Usage mode', async () => {
  serve(() => new Promise(() => {}), ['read', 'usage']);
  const { target } = mountWithState(CostCalculator, {}, { attach: true });

  findControl(target, 'Usage').click();
  await eventually(() =>
    expect(target.querySelector('.skeleton[role="status"]')?.textContent).toContain('Loading providers')
  );
  expect(findButton(target, 'Quote')?.disabled).toBe(true);
});

it('shows QueryError with Retry and disables Quote when providers fail, then recovers on Retry', async () => {
  let providersReachable = false;
  serve(
    routes({
      'GET /api/v1/routes': activeRoutes,
      'GET /api/v1/providers': () => (providersReachable ? providersList : problem(503, 'Providers unavailable')),
      'GET /api/v1/project-memberships': projectsList
    }),
    ['read', 'usage']
  );

  const { target } = mountWithState(CostCalculator, {}, { attach: true });
  findControl(target, 'Usage').click();
  await eventually(() => expect(target.textContent).toContain('Providers unavailable'));
  expect(findButton(target, 'Quote')?.disabled).toBe(true);
  expect(findButton(target, 'Retry')).toBeDefined();

  providersReachable = true;
  clickButton(target, 'Retry');
  await eventually(() => expect(findButton(target, 'Quote')?.disabled).toBe(false));
  expect(target.textContent).not.toContain('Providers unavailable');
  expect(findControl(target, 'Provider', HTMLSelectElement).value).toBe('prov-1');
});

it('shows InlineQueryError with Retry when projects fail while still allowing installation-card quotes', async () => {
  let projectsReachable = false;
  const quoted = vi.fn();
  serve(
    routes({
      'GET /api/v1/routes': activeRoutes,
      'GET /api/v1/providers': providersList,
      'GET /api/v1/project-memberships': () =>
        projectsReachable ? projectsList : problem(503, 'Projects unavailable'),
      'POST /api/v1/pricing/quote': async (request: Request) => {
        quoted(await request.json());
        return json(pricingQuote);
      }
    }),
    ['read', 'usage']
  );

  const { target } = mountWithState(CostCalculator, {}, { attach: true });
  findControl(target, 'Usage').click();
  await eventually(() =>
    expect(target.querySelector('.inline-query-error')?.textContent).toContain('Projects unavailable')
  );
  expect(findButton(target, 'Quote')?.disabled).toBe(false);

  setFieldValue(findControl(target, 'Model'), 'gpt-4o');
  submitForm(target);
  await eventually(() => expect(quoted).toHaveBeenCalledWith(expect.objectContaining({ project_id: null })));
  await eventually(() => expect(target.textContent).toContain('0.025 USD'));

  projectsReachable = true;
  clickButton(target, 'Retry');
  await eventually(() => {
    expect(target.querySelector('.inline-query-error')).toBeNull();
    expect(target.textContent).toContain('Atlas');
  });
});

it.each(['1,000', 'abc', '-1', '1.5'])(
  'blocks invalid route numeric input %j without sending a simulation request and dismisses the error on edit',
  async (invalidValue) => {
    const simulated = vi.fn();
    serve(
      routes({
        'GET /api/v1/routes': activeRoutes,
        'GET /api/v1/providers': providersList,
        'GET /api/v1/project-memberships': projectsList,
        'POST /api/v1/routing/simulate': async (request: Request) => {
          simulated(await request.json());
          return json(simulationDecision);
        }
      }),
      ['read', 'usage']
    );

    const { target } = mountWithState(CostCalculator, {}, { attach: true });
    await eventually(() => expect(findButton(target, 'Simulate')?.disabled).toBe(false));

    setFieldValue(findControl(target, 'Input tokens'), invalidValue);
    submitForm(target);
    await eventually(() =>
      expect(target.querySelector('[role="alert"]')?.textContent).toContain(
        'Input tokens must be a non-negative whole number.'
      )
    );
    expect(simulated).not.toHaveBeenCalled();

    setFieldValue(findControl(target, 'Input tokens'), '500');
    expect(target.querySelector('[role="alert"]')).toBeNull();

    setFieldValue(findControl(target, 'Output token limit'), invalidValue);
    submitForm(target);
    await eventually(() =>
      expect(target.querySelector('[role="alert"]')?.textContent).toContain(
        'Output token limit must be a non-negative whole number.'
      )
    );
    expect(simulated).not.toHaveBeenCalled();
  }
);

it('reports a FieldError instead of throwing when Usage startedAt is unparseable and dismisses it on edit', async () => {
  const quoted = vi.fn();
  serve(
    routes({
      'GET /api/v1/routes': activeRoutes,
      'GET /api/v1/providers': providersList,
      'GET /api/v1/project-memberships': projectsList,
      'POST /api/v1/pricing/quote': async (request: Request) => {
        quoted(await request.json());
        return json(pricingQuote);
      }
    }),
    ['read', 'usage']
  );

  const { target } = mountWithState(CostCalculator, {}, { attach: true });
  findControl(target, 'Usage').click();
  await eventually(() => expect(findButton(target, 'Quote')?.disabled).toBe(false));

  setFieldValue(findControl(target, 'Model'), 'gpt-4o');
  const startedAt = findControl(target, 'Started at');
  startedAt.type = 'text';
  setFieldValue(startedAt, 'not-a-date');
  submitForm(target);

  await eventually(() =>
    expect(target.querySelector('[role="alert"]')?.textContent).toContain('Started at must be a valid date and time.')
  );
  expect(quoted).not.toHaveBeenCalled();

  setFieldValue(startedAt, '');
  expect(target.querySelector('[role="alert"]')).toBeNull();
});

it('clears routeResult immediately when route, input tokens, or output token limit changes', async () => {
  serve(
    routes({
      'GET /api/v1/routes': activeRoutes,
      'GET /api/v1/providers': providersList,
      'GET /api/v1/project-memberships': projectsList,
      'POST /api/v1/routing/simulate': () => json(simulationDecision)
    }),
    ['read', 'usage']
  );

  const { target } = mountWithState(CostCalculator, {}, { attach: true });
  await eventually(() => expect(findButton(target, 'Simulate')?.disabled).toBe(false));

  submitForm(target);
  await eventually(() => expect(target.textContent).toContain('0.01 USD'));

  setFieldValue(findControl(target, 'Input tokens'), '200');
  expect(target.textContent).not.toContain('0.01 USD');

  submitForm(target);
  await eventually(() => expect(target.textContent).toContain('0.01 USD'));

  setFieldValue(findControl(target, 'Output token limit'), '100');
  expect(target.textContent).not.toContain('0.01 USD');

  submitForm(target);
  await eventually(() => expect(target.textContent).toContain('0.01 USD'));

  setFieldValue(target.querySelector<HTMLSelectElement>('form.route-form select')!, 'chat-fast');
  expect(target.textContent).not.toContain('0.01 USD');
});

it('clears quoteResult immediately when any Usage form field changes', async () => {
  serve(
    routes({
      'GET /api/v1/routes': activeRoutes,
      'GET /api/v1/providers': providersList,
      'GET /api/v1/project-memberships': projectsList,
      'POST /api/v1/pricing/quote': () => json(pricingQuote)
    }),
    ['read', 'usage']
  );

  const { target } = mountWithState(CostCalculator, {}, { attach: true });
  findControl(target, 'Usage').click();
  await eventually(() => expect(findButton(target, 'Quote')?.disabled).toBe(false));

  setFieldValue(findControl(target, 'Model'), 'gpt-4o');
  submitForm(target);
  await eventually(() => expect(target.textContent).toContain('0.025 USD'));

  setFieldValue(findControl(target, 'Model'), 'gpt-4.1');
  expect(target.textContent).not.toContain('0.025 USD');

  submitForm(target);
  await eventually(() => expect(target.textContent).toContain('0.025 USD'));

  setFieldValue(findControl(target, 'Input tokens'), '1000');
  expect(target.textContent).not.toContain('0.025 USD');

  submitForm(target);
  await eventually(() => expect(target.textContent).toContain('0.025 USD'));

  findControl(target, 'Batch discount applies').click();
  await eventually(() => expect(target.textContent).not.toContain('0.025 USD'));
});

it('announces resolved usage quotes and incomplete-rate warnings politely via StatusAnnouncer', async () => {
  let complete = true;
  serve(
    routes({
      'GET /api/v1/routes': activeRoutes,
      'GET /api/v1/providers': providersList,
      'GET /api/v1/project-memberships': projectsList,
      'POST /api/v1/pricing/quote': () => json({ ...pricingQuote, complete })
    }),
    ['read', 'usage']
  );

  const { target } = mountWithState(CostCalculator, {}, { attach: true });
  findControl(target, 'Usage').click();
  await eventually(() => expect(findButton(target, 'Quote')?.disabled).toBe(false));

  const status = target.querySelector('p.sr-only[role="status"]');
  expect(status).not.toBeNull();
  expect(status?.getAttribute('aria-atomic')).toBe('true');
  expect(status?.textContent).toBe('');

  setFieldValue(findControl(target, 'Model'), 'gpt-4o');
  submitForm(target);
  await eventually(() => expect(status?.textContent).toBe('Quote calculated: 0.025 USD.'));

  complete = false;
  submitForm(target);
  await eventually(() =>
    expect(status?.textContent).toBe('Quote calculated: 0.025 USD. Some dimensions have no rate.')
  );
});

it('aborts pending route simulation on input edit, re-enables Simulate immediately, and discards stale responses', async () => {
  const requests: Array<{ signal: AbortSignal; reply: ReturnType<typeof deferred<Response>> }> = [];
  serve(
    routes({
      'GET /api/v1/routes': activeRoutes,
      'GET /api/v1/providers': providersList,
      'GET /api/v1/project-memberships': projectsList,
      'POST /api/v1/routing/simulate': (request: Request) => {
        const reply = deferred<Response>();
        requests.push({ signal: request.signal, reply });
        return reply.promise;
      }
    }),
    ['read', 'usage']
  );

  const { target } = mountWithState(CostCalculator, {}, { attach: true });
  await eventually(() => expect(findButton(target, 'Simulate')?.disabled).toBe(false));

  submitForm(target);
  await eventually(() => expect(requests).toHaveLength(1));
  expect(requests[0].signal.aborted).toBe(false);
  const busySimulate = findButton(target, 'Simulating…');
  expect(busySimulate?.getAttribute('aria-busy')).toBe('true');
  expect(busySimulate?.getAttribute('aria-disabled')).toBe('true');

  setFieldValue(findControl(target, 'Input tokens'), '250');

  expect(requests[0].signal.aborted).toBe(true);
  const readySimulate = findButton(target, 'Simulate');
  expect(readySimulate?.getAttribute('aria-busy')).toBeNull();
  expect(readySimulate?.getAttribute('aria-disabled')).toBeNull();
  expect(readySimulate?.disabled).toBe(false);

  // Even if the superseded request resolves late, it must not populate routeResult or an error.
  requests[0].reply.resolve(json(simulationDecision));
  await Promise.resolve();
  expect(target.textContent).not.toContain('0.01 USD');
  expect(target.querySelector('[role="alert"]')).toBeNull();

  // Submitting immediately after the edit runs a new request and shows only the latest result.
  submitForm(target);
  await eventually(() => expect(requests).toHaveLength(2));
  expect(requests[1].signal.aborted).toBe(false);

  requests[1].reply.resolve(
    json([{ ...simulationDecision[0], estimated_cost: { minimum: '0.42', maximum: '0.84', currency: 'USD' } }])
  );
  await eventually(() => expect(target.textContent).toContain('0.42 USD'));
  expect(target.textContent).not.toContain('0.01 USD');
  expect(target.querySelector('[role="alert"]')).toBeNull();
});

it('aborts pending usage quote on field edit, re-enables Quote immediately, and suppresses stale announcements', async () => {
  const requests: Array<{ signal: AbortSignal; reply: ReturnType<typeof deferred<Response>> }> = [];
  serve(
    routes({
      'GET /api/v1/routes': activeRoutes,
      'GET /api/v1/providers': providersList,
      'GET /api/v1/project-memberships': projectsList,
      'POST /api/v1/pricing/quote': (request: Request) => {
        const reply = deferred<Response>();
        requests.push({ signal: request.signal, reply });
        return reply.promise;
      }
    }),
    ['read', 'usage']
  );

  const { target } = mountWithState(CostCalculator, {}, { attach: true });
  findControl(target, 'Usage').click();
  await eventually(() => expect(findButton(target, 'Quote')?.disabled).toBe(false));

  const status = target.querySelector('p.sr-only[role="status"]');
  setFieldValue(findControl(target, 'Model'), 'gpt-4o');
  submitForm(target);
  await eventually(() => expect(requests).toHaveLength(1));
  expect(requests[0].signal.aborted).toBe(false);
  const busyQuote = findButton(target, 'Pricing…');
  expect(busyQuote?.getAttribute('aria-busy')).toBe('true');
  expect(busyQuote?.getAttribute('aria-disabled')).toBe('true');

  setFieldValue(findControl(target, 'Model'), 'gpt-4.1');

  expect(requests[0].signal.aborted).toBe(true);
  const readyQuote = findButton(target, 'Quote');
  expect(readyQuote?.getAttribute('aria-busy')).toBeNull();
  expect(readyQuote?.getAttribute('aria-disabled')).toBeNull();
  expect(readyQuote?.disabled).toBe(false);

  // Late response from the aborted request must not render or announce a stale quote.
  requests[0].reply.resolve(json(pricingQuote));
  await Promise.resolve();
  expect(target.textContent).not.toContain('0.025 USD');
  expect(status?.textContent).toBe('');
  expect(target.querySelector('[role="alert"]')).toBeNull();

  // Submitting immediately after the edit succeeds and displays/announces only the latest quote.
  submitForm(target);
  await eventually(() => expect(requests).toHaveLength(2));
  expect(requests[1].signal.aborted).toBe(false);

  requests[1].reply.resolve(json({ ...pricingQuote, cost: '0.125', charge: '0.125' }));
  await eventually(() => expect(target.textContent).toContain('0.125 USD'));
  expect(status?.textContent).toBe('Quote calculated: 0.125 USD.');
  expect(target.textContent).not.toContain('0.025 USD');
  expect(target.querySelector('[role="alert"]')).toBeNull();
});

it('aborts active calculator requests on unmount and principal change', async () => {
  const simulateSignals: AbortSignal[] = [];
  const quoteSignals: AbortSignal[] = [];
  serve(
    routes({
      'GET /api/v1/routes': activeRoutes,
      'GET /api/v1/providers': providersList,
      'GET /api/v1/project-memberships': projectsList,
      'POST /api/v1/routing/simulate': (request: Request) => {
        simulateSignals.push(request.signal);
        return new Promise<Response>((_resolve, reject) => {
          request.signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')));
        });
      },
      'POST /api/v1/pricing/quote': (request: Request) => {
        quoteSignals.push(request.signal);
        return new Promise<Response>((_resolve, reject) => {
          request.signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')));
        });
      }
    }),
    ['read', 'usage']
  );

  // Unmount aborts active simulation request.
  const firstMount = mountWithState(CostCalculator, {}, { attach: true });
  await eventually(() => expect(findButton(firstMount.target, 'Simulate')?.disabled).toBe(false));
  submitForm(firstMount.target);
  await eventually(() => expect(simulateSignals).toHaveLength(1));
  expect(simulateSignals[0].aborted).toBe(false);
  await firstMount.unmount();
  expect(simulateSignals[0].aborted).toBe(true);

  // Principal change aborts active quote request.
  const secondMount = mountWithState(CostCalculator, {}, { attach: true });
  findControl(secondMount.target, 'Usage').click();
  await eventually(() => expect(findButton(secondMount.target, 'Quote')?.disabled).toBe(false));
  setFieldValue(findControl(secondMount.target, 'Model'), 'gpt-4o');
  submitForm(secondMount.target);
  await eventually(() => expect(quoteSignals).toHaveLength(1));
  expect(quoteSignals[0].aborted).toBe(false);

  authLifecycle.establishSession({
    user: {
      id: 'other-user',
      email: 'other@example.test',
      display_name: 'Other',
      role: 'owner',
      access_scope: 'global',
      operations: ['read', 'usage']
    },
    csrf_token: 'other-csrf'
  });

  expect(quoteSignals[0].aborted).toBe(true);
  expect(secondMount.target.querySelector('[role="alert"]')).toBeNull();
});
