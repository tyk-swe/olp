import type { ActiveRoute, Catalog } from '#lib/domain/routes/api.js';
import { selectActiveRoutes } from '#lib/domain/routes/api.js';
import type { ProjectRouteGroups } from '#lib/domain/projects/api.js';
import type { components } from '#lib/management/schema.js';
import type { CreateApiKeyInput } from './api';
import type { SdkExample } from './sdkSnippets';

export type ConnectionPolicy = Pick<
  CreateApiKeyInput,
  'scopes' | 'project_id' | 'allowed_routes' | 'allowed_route_groups' | 'allowed_toolsets'
> & { paused_at?: string | null };

export function selectConnectionExample(
  policy: ConnectionPolicy,
  routes: ActiveRoute[],
  groups: ProjectRouteGroups['groups'] | undefined,
  catalog: Catalog | undefined
) {
  const allowedRoutes = [
    ...(policy.allowed_routes ?? []),
    ...(policy.allowed_route_groups ?? []).flatMap((name) => groups?.[name] ?? [])
  ];
  const restricted = (policy.allowed_routes?.length ?? 0) > 0 || (policy.allowed_route_groups?.length ?? 0) > 0;
  const active = selectActiveRoutes(routes).filter((route) => route.project_id === (policy.project_id ?? null));
  const activeBySlug = new Map(active.map((route) => [route.slug, route]));
  const candidates = restricted ? allowedRoutes.map((slug) => activeBySlug.get(slug)) : active;
  return candidates
    .filter((route) => route !== undefined)
    .map((route) => routeExample(route, catalog))
    .find((example) => example !== undefined);
}

export type RouteConnectionExample = { route: string; sdks: SdkExample[] };

export function selectRouteConnectionExample(
  route: ActiveRoute,
  catalog: Catalog | undefined
): RouteConnectionExample | undefined {
  const fromCatalog = routeExample(route, catalog);
  if (fromCatalog) return fromCatalog;
  const operations = route.latest_revision.operations;
  if (operations.includes('generation')) {
    return { route: route.slug, sdks: [{ sdk: 'openai', method: 'chat.completions' }] };
  }
  if (operations.includes('embeddings')) {
    return { route: route.slug, sdks: [{ sdk: 'openai', method: 'embeddings' }] };
  }
  return undefined;
}

function routeExample(route: ActiveRoute, catalog: Catalog | undefined): RouteConnectionExample | undefined {
  const samples = catalog?.items.find(({ id }) => id === route.slug)?.samples ?? [];
  for (const operation of ['generation', 'embeddings']) {
    if (!route.latest_revision.operations.includes(operation)) continue;
    const sdks = samples
      .filter((sample) => sample.operation === operation)
      .map(sdkExample)
      .filter((example) => example !== undefined);
    if (sdks.length) return { route: route.slug, sdks };
  }
  return undefined;
}

function sdkExample({ sdk, operation, code }: components['schemas']['CatalogSample']): SdkExample | undefined {
  if (operation === 'embeddings') {
    if (sdk === 'openai') return { sdk, method: 'embeddings' };
    return undefined;
  }
  if (sdk === 'anthropic') return { sdk, method: 'messages' };
  if (sdk === 'gemini') return { sdk, method: 'generateContent' };
  if (/^response = client\.responses\.create\(/m.test(code)) return { sdk, method: 'responses' };
  if (/^response = client\.chat\.completions\.create\(/m.test(code)) return { sdk, method: 'chat.completions' };
  return undefined;
}
