import { describe, expect, it } from 'vitest';
import {
  isWildcardRouteSlug,
  resolveRequestRoute,
  resolveWildcardRoute,
  validateWildcardSuffix,
  validRouteSlug,
  wildcardRoutePrefix,
  wildcardTargetSuffixSuggestions
} from './routeIdentity.js';

describe('routeIdentity wildcard helpers', () => {
  const routes = [
    {
      slug: 'team/chat/*',
      latest_revision: {
        targets: [
          { provider_model: 'gpt-4o' },
          { provider_model: 'gpt-4o-mini' },
          { provider_model: 'gpt-4o' },
          { provider_model: '*' },
          { provider_model: '../invalid' },
          { provider_model: '' }
        ]
      }
    },
    { slug: 'team/chat/exact', latest_revision: { targets: [{ provider_model: 'claude-3-5-sonnet' }] } }
  ];

  it('keeps resolveRequestRoute strict for literal wildcard slugs while resolveWildcardRoute matches them', () => {
    expect(isWildcardRouteSlug('team/chat/*')).toBe(true);
    expect(validRouteSlug('team/chat/*')).toBe(true);
    expect(resolveRequestRoute(routes, 'team/chat/*')).toBeUndefined();
    expect(resolveWildcardRoute(routes, 'team/chat/*')).toBe(routes[0]);
    expect(resolveWildcardRoute(routes, ' team/chat/* ')).toBe(routes[0]);
    expect(resolveWildcardRoute(routes, 'team/chat/exact')).toBeUndefined();
    expect(resolveWildcardRoute(routes, 'unknown/*')).toBeUndefined();
  });

  it('extracts wildcard prefixes only for valid wildcard slugs', () => {
    expect(wildcardRoutePrefix('team/chat/*')).toBe('team/chat/');
    expect(wildcardRoutePrefix(' team/chat/* ')).toBe('team/chat/');
    expect(wildcardRoutePrefix('team/chat')).toBe('');
    expect(wildcardRoutePrefix('team/*/chat')).toBe('');
  });

  it('derives deduplicated concrete suffix suggestions from route targets', () => {
    expect(wildcardTargetSuffixSuggestions(routes[0])).toEqual(['gpt-4o', 'gpt-4o-mini']);
    expect(wildcardTargetSuffixSuggestions(routes[1])).toEqual([]);
  });

  it('validates concrete suffixes against validRouteSlug and resolveRequestRoute', () => {
    const valid = validateWildcardSuffix(routes, 'team/chat/*', 'gpt-4o');
    expect(valid).toEqual({ ok: true, model: 'team/chat/gpt-4o', route: routes[0] });

    const nested = validateWildcardSuffix(routes, 'team/chat/*', 'vendor/model:v1');
    expect(nested).toEqual({ ok: true, model: 'team/chat/vendor/model:v1', route: routes[0] });

    expect(validateWildcardSuffix(routes, 'team/chat/*', '')).toMatchObject({ ok: false });
    expect(validateWildcardSuffix(routes, 'team/chat/*', '   ')).toMatchObject({ ok: false });
    expect(validateWildcardSuffix(routes, 'team/chat/*', '*')).toMatchObject({ ok: false });
    expect(validateWildcardSuffix(routes, 'team/chat/*', 'sub/*')).toMatchObject({ ok: false });
    expect(validateWildcardSuffix(routes, 'team/chat/*', '../escape')).toMatchObject({ ok: false });
    expect(validateWildcardSuffix(routes, 'team/chat/*', 'trailing/')).toMatchObject({ ok: false });
    expect(validateWildcardSuffix(routes, 'team/chat/*', '-leading-dash')).toMatchObject({ ok: false });
  });
});
