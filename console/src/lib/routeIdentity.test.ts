import { describe, expect, it } from 'vitest';

import { isWildcardRouteSlug, validRouteSlug } from './routeIdentity.js';

describe('routeIdentity', () => {
  it.each([
    { slug: 'team-chat', valid: true, wildcard: false },
    { slug: 'anthropic/claude-sonnet-4-6', valid: true, wildcard: false },
    { slug: 'anthropic/*', valid: true, wildcard: true },
    { slug: 'team/anthropic/*', valid: true, wildcard: true },
    { slug: '*', valid: false, wildcard: false },
    { slug: '/*', valid: false, wildcard: false },
    { slug: 'anthropic/*/v1', valid: false, wildcard: false },
    { slug: 'anthropic/*/*', valid: false, wildcard: false },
    { slug: 'anthropic/claude*', valid: false, wildcard: false },
    { slug: 'a'.repeat(255) + '/*', valid: false, wildcard: false },
    { slug: 'a'.repeat(254) + '/*', valid: true, wildcard: true }
  ])('validates $slug', ({ slug, valid, wildcard }) => {
    expect(validRouteSlug(slug)).toBe(valid);
    expect(isWildcardRouteSlug(slug)).toBe(wildcard);
  });
});
