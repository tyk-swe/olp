import { resolve } from '$app/paths';
import type { ManagementRoute } from '#lib/management/requirements.js';

export type EntityKind =
  | 'route'
  | 'provider'
  | 'api_key'
  | 'project'
  | 'session'
  | 'notification_rule'
  | 'notification_destination'
  | 'budget_group'
  | 'guardrail'
  | 'guardrail_policy'
  | 'pricing_revision'
  | 'rate_card'
  | 'rate_card_revision'
  | 'pricing_discount'
  | 'discount';

export type EntityLinkAccess = { allows(route: ManagementRoute): boolean };

export type ResolvedEntityLink = { readonly href: string; readonly route: ManagementRoute };

type EntityLinkSpec = {
  readonly route: ManagementRoute;
  readonly requiresId: boolean;
  readonly path: (id: string) => string;
  readonly sentinels?: readonly string[];
};

const ENTITY_LINK_SPECS: Record<EntityKind, EntityLinkSpec> = {
  route: { route: 'GET /api/v1/routes', requiresId: true, path: (id) => `routes/${encodeURIComponent(id)}` },
  provider: { route: 'GET /api/v1/providers', requiresId: true, path: (id) => `providers/${encodeURIComponent(id)}` },
  api_key: {
    route: 'GET /api/v1/api-keys',
    requiresId: true,
    path: (id) => `keys/${encodeURIComponent(id)}`,
    sentinels: ['system']
  },
  project: {
    route: 'GET /api/v1/project-memberships',
    requiresId: true,
    path: (id) => `projects/${encodeURIComponent(id)}`,
    sentinels: ['unassigned']
  },
  session: {
    route: 'GET /api/v1/requests',
    requiresId: true,
    path: (id) => `requests?session_id=${encodeURIComponent(id)}`,
    sentinels: ['unidentified']
  },
  notification_rule: { route: 'GET /api/v1/notifications/rules', requiresId: false, path: () => 'notifications/rules' },
  notification_destination: {
    route: 'GET /api/v1/notifications/destinations',
    requiresId: false,
    path: () => 'notifications/destinations'
  },
  budget_group: { route: 'GET /api/v1/budget-groups', requiresId: false, path: () => 'budgets/groups' },
  guardrail: { route: 'GET /api/v1/guardrail-policies', requiresId: false, path: () => 'guardrails/policies' },
  guardrail_policy: { route: 'GET /api/v1/guardrail-policies', requiresId: false, path: () => 'guardrails/policies' },
  pricing_revision: { route: 'GET /api/v1/pricing/revisions', requiresId: false, path: () => 'pricing/revisions' },
  rate_card: { route: 'GET /api/v1/rate-cards', requiresId: false, path: () => 'pricing/rate-cards' },
  rate_card_revision: { route: 'GET /api/v1/rate-cards', requiresId: false, path: () => 'pricing/rate-cards' },
  pricing_discount: { route: 'GET /api/v1/pricing/discounts', requiresId: false, path: () => 'pricing/discounts' },
  discount: { route: 'GET /api/v1/pricing/discounts', requiresId: false, path: () => 'pricing/discounts' }
};

const AUDIT_RESOURCE_KIND_MAP: Readonly<Record<string, EntityKind>> = {
  route: 'route',
  provider: 'provider',
  api_key: 'api_key',
  project: 'project',
  notification_rule: 'notification_rule',
  notification_destination: 'notification_destination',
  budget_group: 'budget_group',
  guardrail: 'guardrail',
  guardrail_policy: 'guardrail_policy',
  pricing_revision: 'pricing_revision',
  rate_card: 'rate_card',
  rate_card_revision: 'rate_card_revision',
  pricing_discount: 'pricing_discount',
  discount: 'discount'
};

export function isEntityKind(value: string | null | undefined): value is EntityKind {
  return typeof value === 'string' && Object.prototype.hasOwnProperty.call(ENTITY_LINK_SPECS, value);
}

/** Maps a backend audit resource_type to a routable EntityKind, or null if no console route applies. */
export function normalizeAuditResourceKind(resourceType: string | null | undefined): EntityKind | null {
  if (!resourceType) return null;
  const normalized = resourceType.trim().toLowerCase();
  return AUDIT_RESOURCE_KIND_MAP[normalized] ?? null;
}

/**
 * Resolves an entity type and identifier into a role-gated console link.
 * Returns null when the kind is unsupported, the ID is missing or a sentinel placeholder,
 * or the current user lacks permission to view the destination route.
 */
export function resolveEntityLink(
  kind: EntityKind | string | null | undefined,
  id: string | null | undefined,
  access: EntityLinkAccess
): ResolvedEntityLink | null {
  if (!isEntityKind(kind)) return null;
  const spec = ENTITY_LINK_SPECS[kind];
  if (!access.allows(spec.route)) return null;
  const trimmed = id?.trim() ?? '';
  if (spec.requiresId && !trimmed) return null;
  if (trimmed && spec.sentinels?.includes(trimmed)) return null;
  return { href: resolve(spec.path(trimmed)), route: spec.route };
}
