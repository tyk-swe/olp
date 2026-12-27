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

export function wildcardRoutePrefix(slug: string): string {
  const trimmed = slug.trim();
  return isWildcardRouteSlug(trimmed) ? trimmed.slice(0, -1) : '';
}

export function resolveWildcardRoute<T extends { slug: string }>(routes: readonly T[], model: string): T | undefined {
  const slug = model.trim();
  if (!isWildcardRouteSlug(slug)) return undefined;
  return routes.find((route) => route.slug === slug);
}

export function validateWildcardSuffix<T extends { slug: string }>(
  routes: readonly T[],
  wildcardSlug: string,
  suffix: string
): { ok: true; model: string; route: T } | { ok: false; error: string } {
  const prefix = wildcardRoutePrefix(wildcardSlug);
  const trimmed = suffix.trim();
  if (!trimmed) {
    return { ok: false, error: `Enter or choose a model suffix for ${wildcardSlug.trim()}.` };
  }
  const combined = `${prefix}${trimmed}`;
  if (isWildcardRouteSlug(combined) || trimmed.includes('*')) {
    return { ok: false, error: `Enter a concrete model suffix after ${prefix} without * wildcards.` };
  }
  if (!validRouteSlug(combined)) {
    return {
      ok: false,
      error: `Use valid model slug characters after ${prefix} (total length 1–256, no empty or . / .. segments).`
    };
  }
  const resolved = resolveRequestRoute(routes, combined);
  if (!resolved) {
    return {
      ok: false,
      error: `Enter a valid model suffix after ${prefix} (start with a letter or digit, with no trailing /, empty, or . / .. segments).`
    };
  }
  return { ok: true, model: combined, route: resolved };
}

export function wildcardTargetSuffixSuggestions(route: {
  slug: string;
  latest_revision?: { targets?: readonly { provider_model?: string | null }[] } | null;
}): string[] {
  const prefix = wildcardRoutePrefix(route.slug);
  if (!prefix) return [];
  const suggestions: string[] = [];
  const seen = new Set<string>();
  for (const target of route.latest_revision?.targets ?? []) {
    const candidate = target.provider_model?.trim() ?? '';
    if (!candidate || candidate.includes('*') || seen.has(candidate)) continue;
    const combined = `${prefix}${candidate}`;
    if (!validRouteSlug(combined) || isWildcardRouteSlug(combined) || !resolveRequestRoute([route], combined)) {
      continue;
    }
    seen.add(candidate);
    suggestions.push(candidate);
  }
  return suggestions;
}
