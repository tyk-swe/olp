import { expect, it, vi } from 'vitest';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { assertInvalidFieldLinkage } from '#test/a11y.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import CostCalculator from './CostCalculator.svelte';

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

it('links route and usage validation errors including cross-field tokenShares to their controls via aria-invalid and aria-describedby', async () => {
  serve(
    routes({
      'GET /api/v1/routes': activeRoutes,
      'GET /api/v1/providers': providersList,
      'GET /api/v1/project-memberships': projectsList
    }),
    ['read', 'usage']
  );

  const { target } = mountWithState(CostCalculator, {}, { attach: true });
  await eventually(() => expect(findButton(target, 'Simulate')?.disabled).toBe(false));

  const routeInput = findControl(target, 'Input tokens');
  setFieldValue(routeInput, '-10');
  submitForm(target);
  await eventually(() => assertInvalidFieldLinkage(routeInput, 'Input tokens must be a non-negative whole number.'));

  findControl(target, 'Usage').click();
  await eventually(() => expect(findButton(target, 'Quote')?.disabled).toBe(false));

  // Missing model sets aria-invalid and aria-describedby on Model input
  submitForm(target);
  const modelInput = findControl(target, 'Model');
  await eventually(() => assertInvalidFieldLinkage(modelInput, 'Enter a model name.'));

  // Cross-field token share violation links to token inputs via externalErrorId
  setFieldValue(modelInput, 'gpt-4o');
  setFieldValue(findControl(target, 'Input tokens'), '100');
  setFieldValue(findControl(target, 'Cached input tokens'), '200');
  submitForm(target);
  await eventually(() => {
    assertInvalidFieldLinkage(
      findControl(target, 'Input tokens'),
      'Token shares must fit inside the input and output totals.'
    );
    assertInvalidFieldLinkage(
      findControl(target, 'Cached input tokens'),
      'Token shares must fit inside the input and output totals.'
    );
  });
});
