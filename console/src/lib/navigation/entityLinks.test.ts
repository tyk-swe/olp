import { describe, expect, it } from 'vitest';
import type { ManagementRoute } from '#lib/management/requirements.js';
import { normalizeAuditResourceKind, resolveEntityLink, type EntityKind } from './entityLinks.js';

const allowAll = { allows: () => true };
const allowNone = { allows: () => false };
const allowOnly = (allowed: ManagementRoute) => ({ allows: (route: ManagementRoute) => route === allowed });

describe('resolveEntityLink', () => {
  it.each([
    ['route', 'route-123', '/routes/route-123', 'GET /api/v1/routes'],
    ['provider', 'prov-123', '/providers/prov-123', 'GET /api/v1/providers'],
    ['api_key', 'key-123', '/keys/key-123', 'GET /api/v1/api-keys'],
    ['project', 'proj-123', '/projects/proj-123', 'GET /api/v1/project-memberships'],
    ['session', 'sess/abc 1', '/requests?session_id=sess%2Fabc%201', 'GET /api/v1/requests'],
    ['notification_rule', 'rule-1', '/notifications/rules', 'GET /api/v1/notifications/rules'],
    ['notification_destination', 'dest-1', '/notifications/destinations', 'GET /api/v1/notifications/destinations'],
    ['budget_group', 'grp-1', '/budgets/groups', 'GET /api/v1/budget-groups'],
    ['guardrail', 'grd-1', '/guardrails/policies', 'GET /api/v1/guardrail-policies'],
    ['guardrail_policy', 'pol-1', '/guardrails/policies', 'GET /api/v1/guardrail-policies'],
    ['pricing_revision', 'rev-1', '/pricing/revisions', 'GET /api/v1/pricing/revisions'],
    ['rate_card', 'rc-1', '/pricing/rate-cards', 'GET /api/v1/rate-cards'],
    ['rate_card_revision', 'rcr-1', '/pricing/rate-cards', 'GET /api/v1/rate-cards'],
    ['pricing_discount', 'disc-1', '/pricing/discounts', 'GET /api/v1/pricing/discounts'],
    ['discount', 'disc-2', '/pricing/discounts', 'GET /api/v1/pricing/discounts']
  ] satisfies [EntityKind, string, string, ManagementRoute][])(
    'maps %s to %s when permitted',
    (kind, id, expectedHref, expectedRoute) => {
      const resolved = resolveEntityLink(kind, id, allowOnly(expectedRoute));
      expect(resolved).toEqual({ href: expectedHref, route: expectedRoute });
      expect(resolveEntityLink(kind, id, allowNone)).toBeNull();
    }
  );

  it('rejects sentinel values, empty IDs on detail routes, and unknown kinds', () => {
    expect(resolveEntityLink('api_key', 'system', allowAll)).toBeNull();
    expect(resolveEntityLink('project', 'unassigned', allowAll)).toBeNull();
    expect(resolveEntityLink('session', 'unidentified', allowAll)).toBeNull();
    expect(resolveEntityLink('route', '', allowAll)).toBeNull();
    expect(resolveEntityLink('provider', null, allowAll)).toBeNull();
    expect(resolveEntityLink('unknown_entity', 'abc', allowAll)).toBeNull();
  });
});

describe('normalizeAuditResourceKind', () => {
  it('maps supported audit resource types and returns null for unlinked types', () => {
    expect(normalizeAuditResourceKind('route')).toBe('route');
    expect(normalizeAuditResourceKind('Provider')).toBe('provider');
    expect(normalizeAuditResourceKind('api_key')).toBe('api_key');
    expect(normalizeAuditResourceKind('project')).toBe('project');
    expect(normalizeAuditResourceKind('notification_rule')).toBe('notification_rule');
    expect(normalizeAuditResourceKind('notification_destination')).toBe('notification_destination');
    expect(normalizeAuditResourceKind('guardrail_policy')).toBe('guardrail_policy');
    expect(normalizeAuditResourceKind('pricing_revision')).toBe('pricing_revision');
    expect(normalizeAuditResourceKind('rate_card')).toBe('rate_card');
    expect(normalizeAuditResourceKind('pricing_discount')).toBe('pricing_discount');
    expect(normalizeAuditResourceKind('session')).toBeNull();
    expect(normalizeAuditResourceKind('setting')).toBeNull();
    expect(normalizeAuditResourceKind('')).toBeNull();
  });
});
