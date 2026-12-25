const EXACT_ROUTE_SLUG = /^[A-Za-z0-9][A-Za-z0-9._:@/-]{0,255}$/;

function validWildcardPrefix(prefix: string): boolean {
  if (!EXACT_ROUTE_SLUG.test(prefix) || prefix.endsWith('/') || prefix.includes('..')) {
    return false;
  }
  return prefix.split('/').every((segment) => segment !== '' && segment !== '.');
}

export function validRouteSlug(value: string): boolean {
  const trimmed = value.trim();
  if (trimmed.length > 256) return false;
  if (trimmed.endsWith('/*')) {
    return validWildcardPrefix(trimmed.slice(0, -2));
  }
  return EXACT_ROUTE_SLUG.test(trimmed);
}

export function isWildcardRouteSlug(value: string): boolean {
  const trimmed = value.trim();
  return trimmed.endsWith('/*') && validRouteSlug(trimmed);
}
