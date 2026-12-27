import { describe, expect, it } from 'vitest';

import { namedLimitRow, namedLimitsError } from '#lib/features/budgets/namedLimits.js';
import { policyError, policyForm } from '#lib/features/access/end-users/policy.js';
import { groupError } from '#lib/features/access/route-groups/policy.js';

import { emptyBehavior } from './routeBehavior.js';
import { validateRouteEditor, validateTargetRoles, type RouteEditorValues } from './routeEditor.js';
import type { EditableTarget } from './routeTargetModel.js';

describe('route validation and serialization', () => {
  const target: EditableTarget = { providerModelId: 'model', priority: 1, weight: 1, timeoutMs: 5000 };
  const route: RouteEditorValues = {
    slug: 'route',
    operations: ['generation'],
    overallTimeoutMs: 10000,
    maxAttempts: 2,
    targets: [target],
    fidelity: { mode: 'transformed' },
    behavior: emptyBehavior()
  };

  it.each([
    { slug: 'route', valid: true },
    { slug: 'route.name_1-test', valid: true },
    { slug: 'GPT-4o:latest@2026', valid: true },
    { slug: 'a'.repeat(256), valid: true },
    { slug: '', valid: false },
    { slug: '.leading-dot', valid: false },
    { slug: 'team/route', valid: true },
    { slug: 'anthropic/*', valid: true },
    { slug: 'team/anthropic/*', valid: true },
    { slug: '*', valid: false },
    { slug: '/*', valid: false },
    { slug: 'anthropic*', valid: false },
    { slug: 'anthropic/**', valid: false },
    { slug: 'anthropic/*/*', valid: false },
    { slug: 'anthropic/*/claude', valid: false },
    { slug: 'anthropic//*', valid: false },
    { slug: `${'a'.repeat(254)}/*`, valid: true },
    { slug: `${'a'.repeat(255)}/*`, valid: false },
    { slug: 'a'.repeat(257), valid: false }
  ])('validates route and policy names consistently', ({ slug, valid }) => {
    expect(validateRouteEditor({ ...route, slug }) === null).toBe(valid);
    expect(groupError([{ id: 'row', name: slug, routes: 'route' }]) === '').toBe(valid);
    expect(namedLimitsError([namedLimitRow(slug)], 'route') === '').toBe(valid);
    if (slug) expect(policyError({ ...policyForm(), enabled: true, limitTemplate: slug }) === '').toBe(valid);
  });

  it('explains the single trailing /* rule when slug validation fails', () => {
    for (const invalidWildcard of ['org/*/chat', 'org/*/*', 'org*', '*', '/*', 'org//*']) {
      const error = validateRouteEditor({ ...route, slug: invalidWildcard });
      expect(error).toMatch(/single trailing \/\*/i);
    }
    expect(validateRouteEditor({ ...route, slug: '.leading-dot' })).toMatch(/\/\*.*wildcard/i);
  });

  it.each([
    ['route', 100],
    ['template', 64]
  ] as const)('enforces the %s row cap and rejects duplicate trimmed names', (kind, cap) => {
    const rows = Array.from({ length: cap }, (_, index) => namedLimitRow(`entry-${index}`));
    expect(namedLimitsError(rows, kind)).toBe('');
    expect(namedLimitsError([...rows, namedLimitRow('extra')], kind)).not.toBe('');
    expect(namedLimitsError([namedLimitRow('shared'), namedLimitRow(' shared ')], kind)).not.toBe('');
  });

  it('requires at least one serving target and valid shadow rates', () => {
    expect(validateTargetRoles([{ ...target, tags: ['primary', 'large'] }])).toBeNull();
    expect(validateTargetRoles([{ ...target, shadowSampleRate: 0 }])).toMatch(/share/i);
    expect(validateTargetRoles([{ ...target, shadowSampleRate: 1.1 }])).toMatch(/share/i);
    expect(validateTargetRoles([{ ...target, shadowSampleRate: 0.5 }])).toMatch(/serves callers/i);
    expect(validateTargetRoles([target, { ...target, shadowSampleRate: 0.5 }])).toBeNull();
  });

  it('enforces the restrictions for publishing a pass-through route', () => {
    const binding: NonNullable<NonNullable<RouteEditorValues['behavior']>['passthrough']> = {
      dialect: 'bound-native',
      methods: ['GET', 'POST'],
      paths: ['/v1/widgets/*'],
      query: ['limit'],
      headers: ['X-Widget-Mode'],
      acknowledge_opaque_unmetered: true
    };
    const behavior = { ...emptyBehavior(), passthrough: binding };
    const passThrough = {
      ...route,
      operations: ['passthrough'],
      maxAttempts: 1,
      fidelity: { mode: 'strict' as const },
      behavior
    };
    expect(validateRouteEditor(passThrough)).toBeNull();
    expect(validateRouteEditor({ ...passThrough, operations: ['generation'] })).toMatch(
      /only the passthrough operation/i
    );
    expect(validateRouteEditor({ ...passThrough, targets: [target, target] })).toMatch(
      /exactly one serving connection/i
    );
    expect(validateRouteEditor({ ...passThrough, targets: [{ ...target, shadowSampleRate: 0.5 }] })).toMatch(
      /serves callers/i
    );
    expect(validateRouteEditor({ ...passThrough, maxAttempts: 2 })).toMatch(/exactly one attempt/i);
    expect(validateRouteEditor({ ...passThrough, fidelity: { mode: 'transformed' } })).toMatch(
      /cannot declare translation/i
    );
    expect(
      validateRouteEditor({
        ...passThrough,
        behavior: { ...behavior, fallbacks: [{ route: 'backup', on: ['exhausted'] }] }
      })
    ).toMatch(/cannot use fallback/i);
    expect(
      validateRouteEditor({
        ...passThrough,
        behavior: { ...behavior, selectors: [{ id: 'large', when: {}, route: 'backup' }] }
      })
    ).toMatch(/cannot use fallback/i);
    expect(validateRouteEditor({ ...passThrough, behavior: { ...behavior, passthrough: null } })).toMatch(
      /requires a pass-through binding/i
    );
  });
});

describe('gateway tool execution', () => {
  const values: RouteEditorValues = {
    slug: 'workflow',
    operations: ['generation'],
    overallTimeoutMs: 120000,
    maxAttempts: 2,
    targets: [{ providerModelId: 'model', priority: 1, weight: 1, timeoutMs: 60000 }],
    fidelity: { mode: 'transformed' },
    behavior: {
      ...emptyBehavior(),
      tool_execution: 'gateway',
      responses_mcp_items: true,
      toolsets: ['0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607']
    }
  };

  it('requires transformed fidelity for gateway execution', () => {
    expect(validateRouteEditor({ ...values, fidelity: { mode: 'strict' } })).toMatch(/transformed/i);
    expect(validateRouteEditor(values)).toBeNull();
  });
});
