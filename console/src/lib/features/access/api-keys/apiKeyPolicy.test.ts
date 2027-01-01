import { limitForm } from '#lib/features/budgets/limitForm.js';
import { expect, it } from 'vitest';
import { buildApiKeyPolicyInput, compileApiKeyPolicy, createApiKeyFormState, serverFields } from './apiKeyPolicy';
import { validateApiKey } from './keyValidation';
import { apiKey } from './test/fixtures';

it.each([
  ['delegation_pair', [], 'delegation_pair'],
  ['', [' delegation_pair '], 'delegation_pair'],
  ['team, team', [], 'unique'],
  ['', ['team', ' team '], 'unique']
] as const)('rejects invalid attribution requirements %j and pins %j', (required, pins, error) => {
  const defaults = pins.map((key, index) => ({ id: String(index), key, value: 'billing' }));
  const form = { ...createApiKeyFormState(), name: 'Example', attributionPolicy: { required, defaults } };
  expect(compileApiKeyPolicy(form, { kind: 'create' })).toMatchObject({
    ok: false,
    fieldErrors: { advanced: expect.stringContaining(error) }
  });
});

it('includes workflow run limits in a key policy', () => {
  const form = {
    ...createApiKeyFormState(null),
    runLimits: { max_iterations: 3, max_tool_calls: 0, max_concurrent_runs: 2, max_run_cost: '0.25' }
  };
  expect(buildApiKeyPolicyInput(form).run_limits).toEqual(form.runLimits);
});

it('requires a name and limits its length after trimming', () => {
  expect(validateApiKey({ name: '  ' })).toHaveProperty('name', 'Enter a name.');
  expect(validateApiKey({ name: 'x'.repeat(101) })).toHaveProperty('name', 'Use 100 characters or fewer.');
  expect(validateApiKey({ name: ` ${'x'.repeat(100)} ` })).toEqual({});
});

it.each(['requestsPerMinute', 'tokensPerMinute', 'maxConcurrency'] as const)(
  'requires a positive whole number for %s when provided',
  (field) => {
    for (const value of [0, -1, 1.5, Number.NaN, Number.POSITIVE_INFINITY]) {
      expect(validateApiKey({ name: 'key', [field]: value })).toHaveProperty(field, 'Use a positive whole number.');
    }
    expect(validateApiKey({ name: 'key', [field]: 1 })).toEqual({});
  }
);

it.each(['requestsPerMinute', 'maxConcurrency'] as const)(
  'rejects %s above 2147483647 and accepts 2147483647',
  (field) => {
    expect(validateApiKey({ name: 'key', [field]: 2147483648 })).toHaveProperty(field);
    expect(validateApiKey({ name: 'key', [field]: 2147483647 })).toEqual({});
  }
);

it.each(['dailyCostLimit', 'weeklyCostLimit', 'monthlyCostLimit'] as const)(
  'validates the precision and positivity of %s',
  (field) => {
    for (const value of ['0', '0.000', '-1', '1.', '1e3', '1234567890123', '0.1234567890123']) {
      expect(validateApiKey({ name: 'key', [field]: value })).toHaveProperty(field);
    }
    for (const value of ['', '  ', '.1', ' .05 ', ' 0.000000000001 ', '123456789012.123456789012']) {
      expect(validateApiKey({ name: 'key', [field]: value })).toEqual({});
    }
  }
);

it('checks expiry syntax independently of the browser clock', () => {
  expect(validateApiKey({ name: 'key', expiresAt: 'invalid' })).toHaveProperty(
    'expiresAt',
    'Enter a valid expiry date and time.'
  );
  expect(validateApiKey({ name: 'key', expiresAt: '2000-01-01T00:00' })).toEqual({});
  expect(buildApiKeyPolicyInput({ ...createApiKeyFormState(), allowedCIDRs: '192.0.2.1, 2001:db8::1' })).toMatchObject({
    allowed_cidrs: ['192.0.2.1/32', '2001:db8::1/128']
  });
});

it('validates totalCostLimit and budgetDuration together', () => {
  expect(validateApiKey({ name: 'key', totalCostLimit: '50.00', budgetDuration: '10d' })).toEqual({});
  expect(validateApiKey({ name: 'key', totalCostLimit: '50.00', budgetDuration: '' })).toEqual({});
  expect(validateApiKey({ name: 'key', totalCostLimit: '', budgetDuration: '10d' })).toHaveProperty('budgetDuration');
  expect(validateApiKey({ name: 'key', totalCostLimit: '50.00', budgetDuration: '0d' })).toHaveProperty(
    'budgetDuration'
  );
  expect(validateApiKey({ name: 'key', totalCostLimit: '50.00', budgetDuration: '1y' })).toHaveProperty(
    'budgetDuration'
  );
});

it('compiles model_limits, total_cost_limit, and budget_duration into key policy input', () => {
  const form = {
    ...createApiKeyFormState(null),
    name: 'Model capped key',
    allowAllRoutes: true,
    totalCostLimit: '250.00',
    budgetDuration: '30d',
    modelLimits: [
      {
        id: '1',
        name: 'gpt-4o',
        limits: {
          ...limitForm(),
          requests_per_minute: '30',
          tokens_per_minute: '',
          max_concurrency: '5',
          daily_cost_limit: '25.00',
          weekly_cost_limit: '',
          monthly_cost_limit: '',
          total_cost_limit: '100.00',
          budget_duration: '10d',
          cost_basis: 'cost',
          enforcement_mode: 'hard'
        }
      }
    ]
  };
  const compiled = compileApiKeyPolicy(form, { kind: 'create' });
  expect(compiled.ok).toBe(true);
  if (compiled.ok) {
    expect(compiled.value.input).toMatchObject({
      total_cost_limit: '250.00',
      budget_duration: '30d',
      model_limits: {
        'gpt-4o': {
          requests_per_minute: 30,
          max_concurrency: 5,
          daily_cost_limit: '25.00',
          total_cost_limit: '100.00',
          budget_duration: '10d'
        }
      }
    });
  }
});

it('defaults enforcement_mode to hard, preserves soft mode on edit, and maps serverFields', () => {
  const created = createApiKeyFormState(null);
  expect(created.enforcementMode).toBe('hard');
  expect(buildApiKeyPolicyInput(created).enforcement_mode).toBe('hard');

  const softKey = apiKey({ enforcement_mode: 'soft' });
  const edited = createApiKeyFormState(softKey);
  expect(edited.enforcementMode).toBe('soft');
  expect(buildApiKeyPolicyInput(edited, softKey).enforcement_mode).toBe('soft');
  expect(serverFields.enforcement_mode).toBe('enforcementMode');
});

it('allows switching to allowAllRoutes without clearing preserved route and route-group selections until save', () => {
  const form = {
    ...createApiKeyFormState(null),
    name: 'Scoped-to-all key',
    allowAllRoutes: true,
    allowedRoutes: ['openai/gpt-4o'],
    allowedRouteGroups: 'checkout-tier-1'
  };
  const compiled = compileApiKeyPolicy(form, { kind: 'create' });
  expect(compiled.ok).toBe(true);
  if (compiled.ok) {
    expect(compiled.value.input).toMatchObject({
      allow_all_routes: true,
      allowed_routes: [],
      allowed_route_groups: []
    });
  }
});

it('reports limitTemplate and advanced errors alongside invalid named-limit rows without masking them', () => {
  const form = {
    ...createApiKeyFormState(null),
    name: 'Invalid policy key',
    allowAllRoutes: true,
    limitTemplate: 'bad template!',
    scopes: [],
    routeLimits: [
      {
        id: 'row-1',
        name: 'openai/gpt-4o',
        limits: {
          ...limitForm(),
          requests_per_minute: '',
          tokens_per_minute: '',
          max_concurrency: '',
          daily_cost_limit: '-5',
          weekly_cost_limit: '',
          monthly_cost_limit: '',
          total_cost_limit: '',
          budget_duration: '',
          cost_basis: 'cost',
          enforcement_mode: 'hard'
        }
      }
    ]
  };
  const compiled = compileApiKeyPolicy(form, { kind: 'create' });
  expect(compiled).toMatchObject({
    ok: false,
    fieldErrors: {
      limitTemplate: 'Choose a project and a valid limit template name.',
      advanced: 'Select at least one scope.',
      namedLimits: expect.stringContaining('positive decimals')
    }
  });
});

it('keeps per-row named-limit errors off advanced while routing entry-count overflow to advanced', () => {
  const invalidRowForm = {
    ...createApiKeyFormState(null),
    name: 'Row error key',
    allowAllRoutes: true,
    routeLimits: [
      {
        id: 'row-1',
        name: 'openai/gpt-4o',
        limits: {
          ...limitForm(),
          requests_per_minute: '',
          tokens_per_minute: '',
          max_concurrency: '',
          daily_cost_limit: '-1',
          weekly_cost_limit: '',
          monthly_cost_limit: '',
          total_cost_limit: '',
          budget_duration: '',
          cost_basis: 'cost',
          enforcement_mode: 'hard'
        }
      }
    ]
  };
  const rowResult = compileApiKeyPolicy(invalidRowForm, { kind: 'create' });
  expect(rowResult.ok).toBe(false);
  if (!rowResult.ok) {
    expect(rowResult.fieldErrors.namedLimits).toBeTruthy();
    expect(rowResult.fieldErrors.advanced).toBeUndefined();
  }

  const overflowForm = {
    ...createApiKeyFormState(null),
    name: 'Overflow key',
    allowAllRoutes: true,
    routeLimits: Array.from({ length: 101 }, (_, index) => ({
      id: `row-${index}`,
      name: `route-${index}`,
      limits: {
        ...limitForm(),
        requests_per_minute: '',
        tokens_per_minute: '',
        max_concurrency: '',
        daily_cost_limit: '',
        weekly_cost_limit: '',
        monthly_cost_limit: '',
        total_cost_limit: '',
        budget_duration: '',
        cost_basis: 'cost',
        enforcement_mode: 'hard'
      }
    }))
  };
  expect(compileApiKeyPolicy(overflowForm, { kind: 'create' })).toMatchObject({
    ok: false,
    fieldErrors: { advanced: 'Use at most 100 routes.' }
  });
});

it('validates and compiles auto_rotate and auto_rotate_overlap_seconds', () => {
  const created = createApiKeyFormState(null);
  expect(created.autoRotate).toBe(false);
  expect(created.autoRotateOverlapSeconds).toBe('');
  expect(serverFields.auto_rotate).toBe('autoRotate');
  expect(serverFields.auto_rotate_overlap_seconds).toBe('autoRotateOverlapSeconds');

  // Enabling autoRotate without rotationIntervalDays fails validation.
  const missingInterval = { ...created, name: 'Auto key', allowAllRoutes: true, autoRotate: true };
  expect(compileApiKeyPolicy(missingInterval, { kind: 'create' })).toMatchObject({
    ok: false,
    fieldErrors: { rotationIntervalDays: 'Set a rotation interval before enabling automatic rotation.' }
  });

  // Out-of-bounds overlap fails validation.
  const badOverlap = { ...missingInterval, rotationIntervalDays: '30', autoRotateOverlapSeconds: '30' };
  expect(compileApiKeyPolicy(badOverlap, { kind: 'create' })).toMatchObject({
    ok: false,
    fieldErrors: { autoRotateOverlapSeconds: expect.stringContaining('60 to 86400') }
  });

  // Valid autoRotate compiles cleanly and preserves on edit.
  const valid = compileApiKeyPolicy(
    { ...missingInterval, rotationIntervalDays: '30', autoRotateOverlapSeconds: '3600' },
    { kind: 'create' }
  );
  expect(valid.ok).toBe(true);
  if (valid.ok) {
    expect(valid.value.input).toMatchObject({
      rotation_interval_days: 30,
      auto_rotate: true,
      auto_rotate_overlap_seconds: 3600
    });
  }

  const existing = apiKey({ rotation_interval_days: 90, auto_rotate: true, auto_rotate_overlap_seconds: 7200 });
  const edited = createApiKeyFormState(existing);
  expect(edited.autoRotate).toBe(true);
  expect(edited.autoRotateOverlapSeconds).toBe('7200');
});
