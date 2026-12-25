const EXACT_ROUTE_SLUG = /^[A-Za-z0-9][A-Za-z0-9._:@/-]{0,255}$/;

export function isWildcardRouteSlug(value: string): boolean {
  const trimmed = value.trim();
  return trimmed.length <= 256 && trimmed.endsWith('/*') && EXACT_ROUTE_SLUG.test(trimmed.slice(0, -2));
}

export function validRouteSlug(value: string): boolean {
  const trimmed = value.trim();
  if (trimmed.length > 256) return false;
  if (trimmed.endsWith('/*')) return EXACT_ROUTE_SLUG.test(trimmed.slice(0, -2));
  return EXACT_ROUTE_SLUG.test(trimmed);
}
