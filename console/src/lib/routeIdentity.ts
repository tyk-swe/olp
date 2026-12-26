const EXACT_ROUTE_SLUG = /^[A-Za-z0-9][A-Za-z0-9._:@/-]{0,255}$/;

function validWildcardPath(path: string): boolean {
  if (!EXACT_ROUTE_SLUG.test(path) || path.endsWith('/') || path.includes('..')) {
    return false;
  }
  return path.split('/').every((segment) => segment !== '' && segment !== '.');
}

export function validRouteSlug(value: string): boolean {
  const trimmed = value.trim();
  if (trimmed.length > 256) return false;
  if (trimmed.endsWith('/*')) {
    return validWildcardPath(trimmed.slice(0, -2));
  }
  return EXACT_ROUTE_SLUG.test(trimmed);
}

export function isWildcardRouteSlug(value: string): boolean {
  const trimmed = value.trim();
  return trimmed.endsWith('/*') && validRouteSlug(trimmed);
}

export function resolveRequestRoute<T extends { slug: string }>(routes: readonly T[], model: string): T | undefined {
  const slug = model.trim();
  if (isWildcardRouteSlug(slug)) return undefined;
  let best: T | undefined;
  for (const route of routes) {
    if (route.slug === slug) return route;
    if (best && best.slug.length >= route.slug.length) continue;
    if (isWildcardRouteSlug(route.slug) && slug.startsWith(route.slug.slice(0, -1))) best = route;
  }
  // Match the gateway's longest prefix before validating the captured suffix.
  return best && validWildcardPath(slug.slice(best.slug.length - 1)) ? best : undefined;
}
